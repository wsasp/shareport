package publish

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type receiveError struct {
	status  int
	message string
}

func (e *receiveError) Error() string { return e.message }

var (
	errOverlap       = &receiveError{409, "收件目录与发布映射重叠，请选择其他目录。"}
	errReceiveTarget = &receiveError{503, "保存目录不可用或不可写，请检查磁盘和目录权限。"}
	errReceiveDisk   = &receiveError{507, "收件磁盘空间不足，需要保留至少 1 GiB 余量。"}
	errReceiveLimit  = &receiveError{429, "同时进行的上传过多，请等待其他文件完成。"}
	errReceiveStale  = &receiveError{410, "上传已取消、过期或被撤销，请重新选择文件。"}
	errReceiveDigest = &receiveError{422, "文件内容校验失败，请重新选择原文件上传。"}
)

func (p *Service) registerReceivers(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/local/receivers", p.listReceivers)
	mux.HandleFunc("POST /api/local/receivers", p.createReceiver)
	mux.HandleFunc("PATCH /api/local/receivers/{receiver}", p.updateReceiver)
	mux.HandleFunc("DELETE /api/local/receivers/{receiver}", p.manageReceiver)
	mux.HandleFunc("POST /api/local/receivers/{receiver}/{action}", p.manageReceiver)
	mux.HandleFunc("GET /api/local/receivers/{receiver}/receipts", p.listReceipts)
	mux.HandleFunc("DELETE /api/local/receivers/{receiver}/receipts/{record}", p.deleteReceivedFile)
	mux.HandleFunc("POST /api/local/receivers/{receiver}/receipts/{record}/publish", p.publishReceipt)
	mux.HandleFunc("GET /api/local/receivers/{receiver}/receipts/{record}/download", p.original(p.receiptFile))
	mux.HandleFunc("GET /api/local/receivers/{receiver}/receipts/{record}/preview", p.preview(p.receiptFile))
	mux.HandleFunc("GET /api/local/receivers/{receiver}/receipts/{record}/preview/{page}", p.preview(p.receiptFile))
}

func (p *Service) listReceivers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := p.store.db.QueryContext(ctx, "SELECT "+receiverColumns+" FROM receive_tasks ORDER BY rowid DESC")
	if err != nil {
		failed(w, err)
		return
	}
	list := []receiver{}
	for rows.Next() {
		item, err := scanReceiver(rows)
		if err != nil {
			rows.Close()
			failed(w, err)
			return
		}
		list = append(list, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		failed(w, err)
		return
	}
	address := p.network.Address()
	for i := range list {
		item := &list[i]
		err = p.store.db.QueryRowContext(ctx, "SELECT count(*) FROM receive_receipts WHERE receiver=?", item.ID).Scan(&item.Count)
		if err != nil {
			failed(w, err)
			return
		}
		item.Status = "stopped"
		if !item.Running {
			continue
		}
		if address == "" {
			item.Status = "offline"
			continue
		}
		root, _, err := verifiedRoot(item.Target, item.key)
		if err != nil {
			item.Status = "unavailable"
			continue
		}
		root.Close()
		token, err := p.store.tokens.recover(item.token)
		if err != nil {
			item.Status = "unavailable"
			continue
		}
		item.Status = "running"
		item.URL = address + "/r/" + string(token)
	}
	respond(w, 200, list)
}

type receiverInput struct {
	Name        string
	Description string
	Target      string
	Password    *string
	Start       bool
}

func (input *receiverInput) valid() bool {
	input.Name = strings.TrimSpace(input.Name)
	input.Description = strings.TrimSpace(input.Description)
	input.Target = strings.TrimSpace(input.Target)
	return goodName(input.Name) && len([]rune(input.Description)) <= 2000 && (input.Password == nil || len(*input.Password) <= 256)
}

func (p *Service) createReceiver(w http.ResponseWriter, r *http.Request) {
	var input receiverInput
	if !payload(w, r, &input) {
		return
	}
	if !input.valid() {
		failed(w, errInvalid)
		return
	}
	var digest []byte
	var err error
	if input.Password != nil && *input.Password != "" {
		digest, err = hashPassword(*input.Password)
		if err != nil {
			failed(w, err)
			return
		}
	}
	hash, secret, err := p.store.newToken()
	if err != nil {
		failed(w, err)
		return
	}
	p.mutation.Lock()
	defer p.mutation.Unlock()
	ctx := r.Context()
	target, key, err := p.receiveTarget(ctx, input.Target)
	if err != nil {
		failed(w, err)
		return
	}
	id := rand.Text()
	running := input.Start && p.network.Address() != ""
	_, err = p.store.db.ExecContext(ctx, "INSERT INTO receive_tasks(id,name,description,target,target_key,running,token_hash,token_secret,password) VALUES(?,?,?,?,?,?,?,?,?)",
		id, input.Name, input.Description, target, key, running, hash, secret, digest)
	if err != nil {
		failed(w, err)
		return
	}
	item, err := p.store.receiver(ctx, id)
	if err != nil {
		failed(w, err)
		return
	}
	respond(w, 201, item)
}

func (p *Service) updateReceiver(w http.ResponseWriter, r *http.Request) {
	var input receiverInput
	if !payload(w, r, &input) {
		return
	}
	if !input.valid() {
		failed(w, errInvalid)
		return
	}
	var digest []byte
	var err error
	if input.Password != nil && *input.Password != "" {
		digest, err = hashPassword(*input.Password)
		if err != nil {
			failed(w, err)
			return
		}
	}
	p.mutation.Lock()
	defer p.mutation.Unlock()
	ctx, id := r.Context(), r.PathValue("receiver")
	item, err := p.store.receiver(ctx, id)
	if err != nil {
		failed(w, err)
		return
	}
	target, key, err := p.receiveTarget(ctx, input.Target)
	if err != nil {
		failed(w, err)
		return
	}
	passwordChange := input.Password != nil
	if !passwordChange {
		digest = item.password
	}
	err = p.store.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE receive_tasks SET name=?,description=?,target=?,target_key=?,password=?,version=version+? WHERE id=?",
			input.Name, input.Description, target, key, digest, passwordChange, id); err != nil {
			return err
		}
		if passwordChange {
			return revokeUploads(ctx, tx, id)
		}
		return nil
	})
	if err != nil {
		failed(w, err)
		return
	}
	if passwordChange {
		p.receive.auth.revoke(id)
		p.receive.signal()
	}
	w.WriteHeader(204)
}

func (p *Service) manageReceiver(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	ctx, id := r.Context(), r.PathValue("receiver")
	item, err := p.store.receiver(ctx, id)
	if err != nil {
		failed(w, err)
		return
	}
	action := r.PathValue("action")
	if r.Method == http.MethodDelete {
		action = "delete"
	}
	if action == "start" {
		if p.network.Address() == "" {
			problem(w, 409, "访客服务尚未就绪，请检查本机服务状态。")
			return
		}
		_, key, err := p.receiveTarget(ctx, item.Target)
		if err == nil && key != item.key {
			err = errReceiveTarget
		}
		if err != nil {
			failed(w, err)
			return
		}
		_, err = p.store.db.ExecContext(ctx, "UPDATE receive_tasks SET running=1 WHERE id=?", id)
		if err != nil {
			failed(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	var digest []byte
	if action == "password" {
		var input struct{ Password *string }
		if !payload(w, r, &input) {
			return
		}
		if input.Password == nil || len(*input.Password) > 256 {
			failed(w, errInvalid)
			return
		}
		if *input.Password != "" {
			digest, err = hashPassword(*input.Password)
			if err != nil {
				failed(w, err)
				return
			}
		}
	}
	err = p.store.change(ctx, func(tx *sql.Tx) error {
		var err error
		switch action {
		case "stop":
			_, err = tx.ExecContext(ctx, "UPDATE receive_tasks SET running=0,version=version+1 WHERE id=?", id)
		case "password":
			_, err = tx.ExecContext(ctx, "UPDATE receive_tasks SET password=?,version=version+1 WHERE id=?", digest, id)
		case "reset-link":
			hash, secret, keyErr := p.store.newToken()
			if keyErr != nil {
				return keyErr
			}
			_, err = tx.ExecContext(ctx, "UPDATE receive_tasks SET token_hash=?,token_secret=?,version=version+1 WHERE id=?", hash, secret, id)
		case "delete":
			_, err = tx.ExecContext(ctx, "DELETE FROM receive_tasks WHERE id=?", id)
		default:
			return errMissing
		}
		if err != nil {
			return err
		}
		return revokeUploads(ctx, tx, id)
	})
	if err != nil {
		failed(w, err)
		return
	}
	p.receive.auth.revoke(id)
	p.receive.signal()
	w.WriteHeader(204)
}

func revokeUploads(ctx context.Context, tx *sql.Tx, id string) error {
	// A moving upload may already have reached disk. Reconciliation checks its
	// recorded identity before deciding whether to finish a receipt or discard staging.
	_, err := tx.ExecContext(ctx, "UPDATE receive_uploads SET phase='revoked' WHERE receiver=? AND phase IN ('creating','receiving','queued')", id)
	return err
}

func overlaps(first, second string) bool { return isWithin(first, second) || isWithin(second, first) }

func (p *Service) receiveTarget(ctx context.Context, value string) (string, string, error) {
	path, err := diskPath(value)
	if err != nil || isWithin(p.dir, path) || stagePath(path) {
		return "", "", errInvalid
	}
	mounts, err := p.store.queryNodes(ctx, "WHERE kind='mount'")
	if err != nil {
		return "", "", err
	}
	for _, mount := range mounts {
		if overlaps(mount.Anchor, path) {
			return "", "", errOverlap
		}
	}
	root, key, err := verifiedRoot(path, "")
	if err != nil {
		return "", "", errReceiveTarget
	}
	defer root.Close()
	probe := ".shareport-write-" + rand.Text()
	file, err := root.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", "", translateDisk(err)
	}
	if err := errors.Join(file.Close(), root.Remove(probe)); err != nil {
		return "", "", translateDisk(err)
	}
	return path, key, nil
}

func (p *Service) validateMount(ctx context.Context, path string) error {
	rows, err := p.store.db.QueryContext(ctx, `SELECT target FROM receive_tasks
		UNION SELECT target FROM receive_uploads WHERE cleaned=0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var target string
		if err := rows.Scan(&target); err != nil {
			return err
		}
		if overlaps(target, path) {
			return errOverlap
		}
	}
	return rows.Err()
}

func (p *Service) listReceipts(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("receiver")
	if _, err := p.store.receiver(ctx, id); err != nil {
		failed(w, err)
		return
	}
	rows, err := p.store.db.QueryContext(ctx, "SELECT "+receiptColumns+" FROM receive_receipts WHERE receiver=? ORDER BY received DESC,upload", id)
	if err != nil {
		failed(w, err)
		return
	}
	defer rows.Close()
	list := []receipt{}
	for rows.Next() {
		item, err := scanReceipt(rows)
		if err != nil {
			failed(w, err)
			return
		}
		file, _, _, err := openReceipt(item)
		item.Unavailable = err != nil
		if err == nil {
			file.Close()
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		failed(w, err)
		return
	}
	respond(w, 200, list)
}

func openReceipt(item receipt) (*os.File, os.FileInfo, fileStamp, error) {
	root, _, err := verifiedRoot(item.Target, item.targetKey)
	if err != nil {
		return nil, nil, fileStamp{}, errSource
	}
	defer root.Close()
	f, info, st, err := exactFile(root, item.Target, item.Name)
	if err != nil {
		return nil, nil, fileStamp{}, err
	}
	if !info.Mode().IsRegular() || st.key != item.fileKey {
		f.Close()
		return nil, nil, fileStamp{}, errSource
	}
	return f, info, st, nil
}

func (p *Service) receiptFile(w http.ResponseWriter, r *http.Request, _ int) (node, *os.File, os.FileInfo, fileStamp, bool) {
	item, err := p.store.receipt(r.Context(), r.PathValue("receiver"), r.PathValue("record"))
	if err == nil {
		f, info, st, openErr := openReceipt(item)
		if openErr == nil {
			return node{ID: item.ID}, f, info, st, true
		}
		err = openErr
	}
	failed(w, err)
	return node{}, nil, nil, fileStamp{}, false
}

func (p *Service) deleteReceivedFile(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	ctx := context.WithoutCancel(r.Context())
	receiverID, recordID := r.PathValue("receiver"), r.PathValue("record")
	item, err := p.store.receipt(ctx, receiverID, recordID)
	if err == nil {
		err = p.store.change(ctx, func(tx *sql.Tx) error {
			if err := requireChange(tx.ExecContext(ctx, "DELETE FROM receive_receipts WHERE receiver=? AND upload=?", receiverID, recordID)); err != nil {
				return err
			}
			return deleteReceiptFile(item)
		})
	}
	if err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *Service) publishReceipt(w http.ResponseWriter, r *http.Request) {
	var input struct{ Space string }
	if !payload(w, r, &input) {
		return
	}
	p.mutation.Lock()
	defer p.mutation.Unlock()
	ctx := r.Context()
	item, err := p.store.receipt(ctx, r.PathValue("receiver"), r.PathValue("record"))
	if err != nil {
		failed(w, err)
		return
	}
	if _, err := p.store.getSpace(ctx, input.Space); err != nil {
		failed(w, err)
		return
	}
	var existing string
	err = p.store.db.QueryRowContext(ctx, "SELECT id FROM nodes WHERE space=? AND receipt_id=?", input.Space, item.ID).Scan(&existing)
	if err == nil {
		w.WriteHeader(204)
		return
	}
	if !errors.Is(err, errMissing) {
		failed(w, err)
		return
	}
	f, _, _, err := openReceipt(item)
	if err != nil {
		failed(w, err)
		return
	}
	defer f.Close()
	n := node{ID: rand.Text(), Space: input.Space, Kind: "file", Source: filepath.Join(item.Target, item.Name), Anchor: item.Target,
		RootKey: item.targetKey, Permissions: allPermissions, ReceiptID: item.ID, fileKey: item.fileKey}
	siblings, err := p.store.queryNodes(ctx, "WHERE space=? AND parent IS NULL", input.Space)
	if err != nil {
		failed(w, err)
		return
	}
	used := make(map[string]bool, len(siblings))
	for _, sibling := range siblings {
		used[strings.ToLower(sibling.Name)] = true
	}
	for index := 1; ; index++ {
		n.Name = numberedName(item.Name, index)
		if !used[strings.ToLower(n.Name)] {
			break
		}
	}
	if err := p.store.saveNode(ctx, n, true); err != nil {
		failed(w, err)
		return
	}
	respond(w, 201, n)
}
