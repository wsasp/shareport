package publish

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

func (p *Service) receiveCommit(w http.ResponseWriter, r *http.Request) {
	if !sameReceiveOrigin(w, r) {
		return
	}
	unlock := p.receive.lock(r.PathValue("upload"))
	defer unlock()
	p.mutation.Lock()
	defer p.mutation.Unlock()
	_, u, ok := p.ownedUpload(w, r)
	if !ok {
		return
	}
	if u.phase == "done" {
		respond(w, 200, u.view())
		return
	}
	if u.phase == "queued" || u.phase == "moving" {
		respond(w, 202, u.view())
		return
	}
	if u.phase != "receiving" {
		failed(w, errReceiveStale)
		return
	}
	target, stage, err := u.roots()
	if err != nil {
		failed(w, err)
		return
	}
	defer target.Close()
	defer stage.Close()
	file, info, _, err := u.data(stage)
	if err != nil {
		failed(w, errReceiveTarget)
		return
	}
	file.Close()
	if info.Size() != u.size {
		problem(w, 409, "文件尚未传输完整。")
		return
	}
	_, err = p.store.db.ExecContext(context.WithoutCancel(r.Context()), "UPDATE receive_uploads SET phase='queued',offset=size WHERE id=?", u.ID)
	if err != nil {
		failed(w, err)
		return
	}
	u.phase = "queued"
	u.offset = u.size
	p.receive.signal()
	respond(w, 202, u.view())
}

func (p *Service) MonitorReceives(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		p.reconcileReceives(ctx)
		select {
		case <-ctx.Done():
			return
		case <-p.receive.wake:
		case <-ticker.C:
		}
	}
}

func (p *Service) receiveCancelRequest(w http.ResponseWriter, r *http.Request) {
	if !sameReceiveOrigin(w, r) {
		return
	}
	owner, ok := ownerKey(w, r)
	if !ok {
		return
	}
	id := r.PathValue("request")
	if !hexKey(id, 16) {
		failed(w, errInvalid)
		return
	}
	p.mutation.Lock()
	defer p.mutation.Unlock()
	item, ok := p.checkReceiver(w, r, true)
	if !ok {
		return
	}
	ctx := r.Context()
	err := p.store.change(ctx, func(tx *sql.Tx) error {
		var phase string
		err := tx.QueryRowContext(ctx, "SELECT phase FROM receive_uploads WHERE receiver=? AND owner=? AND request_id=?", item.ID, owner, id).Scan(&phase)
		if err != nil && !errors.Is(err, errMissing) {
			return err
		}
		if phase == "moving" {
			return &receiveError{409, "文件正在保存，请稍后查看结果。"}
		}
		if phase == "done" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO receive_cancellations VALUES(?,?,?,?,?)", item.ID, item.version, owner, id, time.Now().UnixMilli()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE receive_uploads SET phase='canceled' WHERE receiver=? AND generation=? AND owner=? AND request_id=? AND phase IN ('creating','receiving','queued')", item.ID, item.version, owner, id)
		return err
	})
	if err != nil {
		failed(w, err)
		return
	}
	p.receive.signal()
	w.WriteHeader(204)
}

func (p *Service) reconcileReceives(ctx context.Context) {
	_, _ = p.store.db.ExecContext(ctx, "DELETE FROM receive_cancellations WHERE touched<=?", time.Now().Add(-receiveTTL).UnixMilli())
	_, _ = p.store.db.ExecContext(ctx, "DELETE FROM receive_uploads WHERE cleaned=1 AND receiver NOT IN (SELECT id FROM receive_tasks)")
	list, err := p.store.uploads(ctx, `WHERE phase IN ('queued','moving') OR
		(phase IN ('receiving','creating') AND touched<=?) OR
		(cleaned=0 AND phase IN ('done','canceled','expired','revoked','failed'))
		ORDER BY CASE phase WHEN 'moving' THEN 0 WHEN 'queued' THEN 1 ELSE 2 END,touched`,
		time.Now().Add(-receiveTTL).UnixMilli())
	if err != nil {
		return
	}
	for _, item := range list {
		if ctx.Err() != nil {
			return
		}
		p.reconcileUpload(ctx, item.ID)
	}
}

func (p *Service) reconcileUpload(ctx context.Context, id string) {
	unlock := p.receive.lock(id)
	defer unlock()
	u, err := p.store.upload(ctx, id)
	if err != nil {
		return
	}
	if u.expired(time.Now()) {
		if err := p.uploadPhase(ctx, u.ID, "expired"); err != nil {
			return
		}
		u.phase = "expired"
	}
	switch u.phase {
	case "queued", "moving":
		if err := p.finalizeUpload(ctx, u); err != nil && ctx.Err() == nil {
			message := "保存暂时失败，服务会继续重试。"
			var issue *receiveError
			if errors.As(err, &issue) {
				message = issue.message
			}
			_, _ = p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET last_error=? WHERE id=? AND phase IN ('queued','moving','failed')", message, id)
		}
		latest, err := p.store.upload(ctx, id)
		if err != nil {
			return
		}
		u = latest
	}
	switch u.phase {
	case "done", "canceled", "expired", "revoked", "failed":
		if p.cleanStage(u) == nil {
			_, _ = p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET cleaned=1 WHERE id=?", u.ID)
		}
	}
}

func (p *Service) uploadPhase(ctx context.Context, id, phase string) error {
	_, err := p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET phase=? WHERE id=?", phase, id)
	return err
}

type cancelableRead struct {
	ctx    context.Context
	source io.Reader
}

func (r cancelableRead) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}

func checkUploadData(ctx context.Context, u upload, stage *os.Root) error {
	f, info, _, err := u.data(stage)
	if err != nil {
		return errReceiveTarget
	}
	defer f.Close()
	if info.Size() != u.size {
		return errReceiveDigest
	}
	digest := sha256.New()
	count, err := io.Copy(digest, cancelableRead{ctx, f})
	if err != nil {
		return err
	}
	if count != u.size || hex.EncodeToString(digest.Sum(nil)) != u.digest {
		return errReceiveDigest
	}
	// Flush the file before publishing its final name. Windows requires
	// write access on the handle used for FlushFileBuffers.
	writable, err := stage.OpenFile(u.ID, os.O_RDWR, 0)
	if err != nil {
		return translateDisk(err)
	}
	defer writable.Close()
	identity, err := stamp(writable)
	if err != nil || identity.key != u.dataKey {
		return errReceiveTarget
	}
	return writable.Sync()
}

func (p *Service) finalizeUpload(ctx context.Context, u upload) error {
	target, _, err := verifiedRoot(u.target, u.targetKey)
	if err != nil {
		return errReceiveTarget
	}
	defer target.Close()

	if u.phase == "queued" {
		stage, _, err := verifiedRoot(u.stage(), u.stageKey)
		if err != nil {
			return err
		}
		verify := checkUploadData(ctx, u, stage)
		stage.Close()
		if verify != nil {
			if errors.Is(verify, errReceiveDigest) {
				_, _ = p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET phase='failed' WHERE id=? AND phase='queued'", u.ID)
			}
			return verify
		}
	}

	p.mutation.Lock()
	defer p.mutation.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Finish the journal write even when shutdown starts immediately after a move.
	ctx = context.WithoutCancel(ctx)
	u, err = p.store.upload(ctx, u.ID)
	if err != nil {
		return err
	}
	if u.phase != "queued" && u.phase != "moving" {
		return nil
	}
	if u.phase == "moving" && candidateMatches(target, u) {
		return p.store.finishReceipt(ctx, u, u.candidate)
	}
	item, err := p.store.receiver(ctx, u.receiver)
	if errors.Is(err, errMissing) || err == nil && (!item.Running || u.generation != item.version) {
		return p.uploadPhase(ctx, u.ID, "revoked")
	}
	if err != nil {
		return err
	}
	stage, _, err := verifiedRoot(u.stage(), u.stageKey)
	if err != nil {
		return errReceiveTarget
	}
	defer stage.Close()
	file, _, _, err := u.data(stage)
	if err != nil {
		if _, statErr := stage.Lstat(u.ID); errors.Is(statErr, os.ErrNotExist) {
			return p.uploadPhase(ctx, u.ID, "failed")
		}
		return errReceiveTarget
	}
	file.Close()
	for number := 1; number <= 10_000; number++ {
		name := numberedName(u.name, number)
		if _, err := target.Lstat(name); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return errReceiveTarget
		}
		_, err = p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET phase='moving',candidate=? WHERE id=?", name, u.ID)
		if err != nil {
			return err
		}
		u.phase, u.candidate = "moving", name
		err = moveUploadFile(target, stage, u, name)
		if err != nil {
			if _, conflict := target.Lstat(name); conflict == nil {
				continue
			}
			return translateDisk(err)
		}
		if !candidateMatches(target, u) {
			return errReceiveTarget
		}
		return p.store.finishReceipt(ctx, u, name)
	}
	return p.uploadPhase(ctx, u.ID, "failed")
}

func candidateMatches(target *os.Root, u upload) bool {
	if u.candidate == "" || !validUploadLeaf(u.candidate, 255) {
		return false
	}
	file, info, id, err := exactFile(target, u.target, u.candidate)
	if err != nil {
		return false
	}
	defer file.Close()
	return info.Mode().IsRegular() && id.key == u.dataKey && info.Size() == u.size
}

func (p *Service) cleanStage(u upload) error {
	if !validToken(u.ID) {
		return errInvalid
	}
	target, _, err := verifiedRoot(u.target, u.targetKey)
	if err != nil {
		return errReceiveTarget
	}
	defer target.Close()
	name := filepath.Base(u.stage())
	if _, err := target.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if u.stageKey == "" {
		// Never delete contents if creation did not record ownership.
		return target.Remove(name)
	}
	stage, _, err := verifiedRoot(u.stage(), u.stageKey)
	if err != nil {
		return errReceiveTarget
	}
	for _, leaf := range []string{u.ID, u.ID + ".info", u.ID + ".lock", u.ID + ".stop"} {
		if err := stage.Remove(leaf); err != nil && !errors.Is(err, os.ErrNotExist) {
			stage.Close()
			return err
		}
	}
	stage.Close()
	return target.Remove(name)
}
