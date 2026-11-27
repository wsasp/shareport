package publish

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tus/tusd/v2/pkg/filelocker"
	"github.com/tus/tusd/v2/pkg/filestore"
	tusd "github.com/tus/tusd/v2/pkg/handler"
	"golang.org/x/exp/slog"
)

const (
	receiveChunk   int64 = 4 << 20
	receiveReserve int64 = 1 << 30
	receiveTTL           = 72 * time.Hour
	receiveQueue         = 20
	tusVersion           = "1.0.0"
)

type receiveRuntime struct {
	auth      access
	wake      chan struct{}
	locks     [256]sync.Mutex
	load      sync.Mutex
	active    int
	clients   map[string]int
	freeSpace func(string) (uint64, error)
}

func (rt *receiveRuntime) init() {
	rt.auth.sessions = map[string]guestSession{}
	rt.auth.attempts = map[string]attemptWindow{}
	rt.wake = make(chan struct{}, 1)
	rt.clients = map[string]int{}
	rt.freeSpace = diskFree
}

func (rt *receiveRuntime) signal() {
	select {
	case rt.wake <- struct{}{}:
	default:
	}
}

func (rt *receiveRuntime) lock(id string) func() {
	hash := sha256.Sum256([]byte(id))
	m := &rt.locks[hash[0]]
	m.Lock()
	return m.Unlock
}

func (rt *receiveRuntime) enter(owner []byte) bool {
	rt.load.Lock()
	defer rt.load.Unlock()
	if rt.active >= 4 || rt.clients[string(owner)] >= 2 {
		return false
	}
	rt.active++
	rt.clients[string(owner)]++
	return true
}

func (rt *receiveRuntime) leave(owner []byte) {
	rt.load.Lock()
	defer rt.load.Unlock()
	rt.active--
	key := string(owner)
	rt.clients[key]--
	if rt.clients[key] == 0 {
		delete(rt.clients, key)
	}
}

func (p *Service) registerReceiveGuest(mux *http.ServeMux, index []byte) {
	mux.HandleFunc("GET /r/{token}", func(w http.ResponseWriter, r *http.Request) {
		if !validToken(r.PathValue("token")) {
			http.NotFound(w, r)
			return
		}
		item, err := p.store.receiverByToken(r.Context(), r.PathValue("token"))
		if err != nil && !errors.Is(err, errMissing) {
			failed(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err != nil {
			w.WriteHeader(404)
		} else if !item.Running {
			w.WriteHeader(410)
		}
		if r.Method != http.MethodHead {
			_, _ = w.Write(index)
		}
	})
	mux.HandleFunc("GET /api/receive/{token}", p.receiveInfo)
	mux.HandleFunc("POST /api/receive/{token}/session", p.receiveSession)
	mux.HandleFunc("GET /api/receive/{token}/uploads", p.receiveList)
	mux.HandleFunc("GET /api/receive/{token}/uploads/{upload}", p.receiveResult)
	mux.HandleFunc("POST /api/receive/{token}/uploads/{upload}/commit", p.receiveCommit)
	mux.HandleFunc("DELETE /api/receive/{token}/requests/{request}", p.receiveCancelRequest)
	mux.HandleFunc("POST /tus/{token}/uploads", p.tusCreate)
	mux.HandleFunc("OPTIONS /tus/{token}/uploads", p.tusOptions)
	for _, method := range []string{"HEAD", "PATCH", "DELETE"} {
		mux.HandleFunc(method+" /tus/{token}/uploads/{upload}", p.tusUpload)
	}
}

func receiveCookie(token string) string {
	return "shareport_lite_receive_" + token
}

func sameReceiveOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") == "http://"+r.Host {
		return true
	}
	problem(w, 403, "此请求的来源无效。")
	return false
}

func (p *Service) checkReceiver(w http.ResponseWriter, r *http.Request, requireSession bool) (receiver, bool) {
	token := r.PathValue("token")
	if !validToken(token) {
		failed(w, errMissing)
		return receiver{}, false
	}
	item, err := p.store.receiverByToken(r.Context(), token)
	if err != nil {
		failed(w, err)
		return receiver{}, false
	}
	if !item.Running {
		problem(w, 410, "收件人已停止此任务。")
		return receiver{}, false
	}
	if requireSession && !p.receive.auth.hasCookie(r, receiveCookie(token), item.ID, item.version) {
		problem(w, 401, "请重新验证收件链接。")
		return receiver{}, false
	}
	return item, true
}

func (p *Service) receiveInfo(w http.ResponseWriter, r *http.Request) {
	item, ok := p.checkReceiver(w, r, false)
	if !ok {
		return
	}
	if item.Protected && !p.receive.auth.hasCookie(r, receiveCookie(r.PathValue("token")), item.ID, item.version) {
		problem(w, 401, "请输入收件密码。")
		return
	}
	respond(w, 200, struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Protected   bool   `json:"protected"`
	}{item.Name, item.Description, item.Protected})
}

func (p *Service) receiveSession(w http.ResponseWriter, r *http.Request) {
	if !sameReceiveOrigin(w, r) {
		return
	}
	item, ok := p.checkReceiver(w, r, false)
	if !ok {
		return
	}
	var input struct{ Password string }
	if !payload(w, r, &input) {
		return
	}
	if len(input.Password) > 256 {
		failed(w, errInvalid)
		return
	}
	if item.Protected {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			problem(w, 403, "此请求的来源无效。")
			return
		}
		auth := &p.receive.auth
		now := time.Now()
		if !auth.enter(item.ID, ip, now) {
			w.Header().Set("Retry-After", "60")
			problem(w, 429, "验证次数过多，请稍后再试。")
			return
		}
		valid := len(item.password) == saltSize+32 && subtle.ConstantTimeCompare(item.password[saltSize:], passwordKey(input.Password, item.password[:saltSize])) == 1
		auth.leave(item.ID, ip, valid)
		if !valid {
			problem(w, 401, "密码不正确。")
			return
		}
	}
	latest, ok := p.checkReceiver(w, r, false)
	if !ok {
		return
	}
	if latest.version != item.version {
		problem(w, 401, "访问设置已变化，请重新验证。")
		return
	}
	session := p.receive.auth.mint(space{ID: item.ID, version: item.version}, time.Now())
	http.SetCookie(w, &http.Cookie{Name: receiveCookie(r.PathValue("token")), Value: session, Path: "/", MaxAge: int(guestTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(204)
}

func hexKey(value string, bytes int) bool {
	if len(value) != bytes*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func ownerKey(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	key := r.Header.Get("X-Receive-Key")
	if !hexKey(key, 32) {
		problem(w, 401, "访客恢复凭据不可用。")
		return nil, false
	}
	hash := sha256.Sum256([]byte(strings.ToLower(key)))
	return hash[:], true
}

func (p *Service) ownedUpload(w http.ResponseWriter, r *http.Request) (receiver, upload, bool) {
	item, ok := p.checkReceiver(w, r, true)
	if !ok {
		return receiver{}, upload{}, false
	}
	owner, ok := ownerKey(w, r)
	if !ok {
		return receiver{}, upload{}, false
	}
	if !validToken(r.PathValue("upload")) {
		failed(w, errMissing)
		return receiver{}, upload{}, false
	}
	u, err := p.store.upload(r.Context(), r.PathValue("upload"))
	if err != nil {
		failed(w, err)
		return receiver{}, upload{}, false
	}
	if u.receiver != item.ID || subtle.ConstantTimeCompare(u.owner, owner) != 1 {
		failed(w, errMissing)
		return receiver{}, upload{}, false
	}
	if u.phase != "done" && (u.generation != item.version || u.expired(time.Now())) {
		failed(w, errReceiveStale)
		return receiver{}, upload{}, false
	}
	return item, u, true
}

func (u upload) expired(now time.Time) bool {
	return (u.phase == "creating" || u.phase == "receiving") && now.UnixMilli()-u.touched >= receiveTTL.Milliseconds()
}

type uploadView struct {
	ID        string `json:"id"`
	Request   string `json:"request"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Offset    int64  `json:"offset"`
	State     string `json:"state"`
	SavedName string `json:"savedName,omitempty"`
	Message   string `json:"message,omitempty"`
}

func (u upload) view() uploadView {
	state := u.phase
	if u.expired(time.Now()) {
		state = "expired"
	}
	if state == "creating" {
		state = "receiving"
	}
	if state == "queued" || state == "moving" {
		state = "saving"
	}
	name := ""
	if state == "done" {
		name = u.candidate
	}
	return uploadView{u.ID, u.requestID, u.name, u.size, u.digest, u.offset, state, name, u.lastError}
}

func (p *Service) receiveList(w http.ResponseWriter, r *http.Request) {
	item, ok := p.checkReceiver(w, r, true)
	if !ok {
		return
	}
	owner, ok := ownerKey(w, r)
	if !ok {
		return
	}
	list, err := p.store.uploads(r.Context(), "WHERE receiver=? AND owner=? ORDER BY touched DESC", item.ID, owner)
	if err != nil {
		failed(w, err)
		return
	}
	result := []uploadView{}
	for _, u := range list {
		if u.phase == "done" || u.generation == item.version {
			result = append(result, u.view())
		}
	}
	respond(w, 200, result)
}

func (p *Service) receiveResult(w http.ResponseWriter, r *http.Request) {
	_, u, ok := p.ownedUpload(w, r)
	if ok {
		respond(w, 200, u.view())
	}
}

func tusHeaders(w http.ResponseWriter) {
	w.Header().Set("Tus-Resumable", tusVersion)
	w.Header().Set("Cache-Control", "no-store")
}

func tusRequest(w http.ResponseWriter, r *http.Request) bool {
	tusHeaders(w)
	if r.Header.Get("Tus-Resumable") == tusVersion {
		return true
	}
	w.Header().Set("Tus-Version", tusVersion)
	problem(w, 412, "上传协议版本无效。")
	return false
}

func (p *Service) tusOptions(w http.ResponseWriter, r *http.Request) {
	tusHeaders(w)
	if _, ok := p.checkReceiver(w, r, true); !ok {
		return
	}
	if _, ok := ownerKey(w, r); !ok {
		return
	}
	w.Header().Set("Tus-Version", tusVersion)
	w.Header().Set("Tus-Extension", "creation,termination")
	w.Header().Set("Tus-Max-Size", strconv.FormatInt(maxUploadFileBytes, 10))
	w.WriteHeader(204)
}

func receiveMetadata(raw string) (string, string, bool) {
	items := map[string]string{}
	for _, field := range strings.Split(raw, ",") {
		key, encoded, ok := strings.Cut(strings.TrimSpace(field), " ")
		if !ok || (key != "filename" && key != "sha256") {
			return "", "", false
		}
		if _, dup := items[key]; dup {
			return "", "", false
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !utf8.Valid(data) {
			return "", "", false
		}
		items[key] = string(data)
	}
	name, digest := items["filename"], strings.ToLower(items["sha256"])
	return name, digest, safeUploadName(name) && hexKey(digest, 32)
}

func (p *Service) tusCreate(w http.ResponseWriter, r *http.Request) {
	if !tusRequest(w, r) || !sameReceiveOrigin(w, r) {
		return
	}
	owner, ok := ownerKey(w, r)
	if !ok {
		return
	}
	requestID := r.Header.Get("X-Upload-Request-ID")
	name, digest, metadataOK := receiveMetadata(r.Header.Get("Upload-Metadata"))
	size, err := strconv.ParseInt(r.Header.Get("Upload-Length"), 10, 64)
	if err != nil || size < 0 || !metadataOK || !hexKey(requestID, 16) || r.ContentLength != 0 ||
		r.Header.Get("Upload-Defer-Length") != "" || r.Header.Get("Upload-Concat") != "" {
		failed(w, errInvalid)
		return
	}
	if size > maxUploadFileBytes {
		problem(w, 413, fmt.Sprintf("单个文件不能超过 %d GiB。", maxUploadFileGiB))
		return
	}
	p.mutation.Lock()
	defer p.mutation.Unlock()
	item, ok := p.checkReceiver(w, r, true)
	if !ok {
		return
	}
	ctx := r.Context()
	var canceled bool
	err = p.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM receive_cancellations WHERE receiver=? AND generation=? AND owner=? AND request_id=?)", item.ID, item.version, owner, requestID).Scan(&canceled)
	if err != nil {
		failed(w, err)
		return
	}
	if canceled {
		failed(w, errReceiveStale)
		return
	}
	u, err := scanUpload(p.store.db.QueryRowContext(ctx, "SELECT "+uploadColumns+" FROM receive_uploads WHERE receiver=? AND owner=? AND request_id=?", item.ID, owner, requestID))
	if errors.Is(err, errMissing) {
		u, err = p.reserveUpload(ctx, item, owner, requestID, name, digest, size)
	}
	if err != nil {
		failed(w, err)
		return
	}
	if u.size != size || u.name != name || u.digest != digest {
		problem(w, 409, "此上传请求标识已用于其他文件。")
		return
	}
	if u.generation != item.version || u.expired(time.Now()) || (u.phase != "creating" && u.phase != "receiving" && u.phase != "done" && u.phase != "queued" && u.phase != "moving") {
		failed(w, errReceiveStale)
		return
	}
	if u.phase == "creating" {
		// A lost HTTP response does not abandon a reserved upload.
		if err := p.initStage(context.WithoutCancel(ctx), &u); err != nil {
			failed(w, err)
			return
		}
	}
	w.Header().Set("Location", "/tus/"+r.PathValue("token")+"/uploads/"+u.ID)
	w.Header().Set("Upload-Expires", time.UnixMilli(u.touched).Add(receiveTTL).UTC().Format(http.TimeFormat))
	w.WriteHeader(201)
}

func (p *Service) reserveUpload(ctx context.Context, item receiver, owner []byte, requestID, name, digest string, size int64) (upload, error) {
	ctx = context.WithoutCancel(ctx)
	target, _, err := verifiedRoot(item.Target, item.key)
	if err != nil {
		return upload{}, errReceiveTarget
	}
	defer target.Close()
	free, err := p.receive.freeSpace(item.Target)
	if err != nil {
		return upload{}, translateDisk(err)
	}
	var count int
	if err := p.store.db.QueryRowContext(ctx, `SELECT count(*) FROM receive_uploads WHERE receiver=? AND owner=?
		AND (phase IN ('queued','moving') OR (phase IN ('creating','receiving') AND touched>?))`,
		item.ID, owner, time.Now().Add(-receiveTTL).UnixMilli()).Scan(&count); err != nil {
		return upload{}, err
	}
	if count >= receiveQueue {
		return upload{}, errReceiveLimit
	}
	var reserved int64
	volume, _, _ := strings.Cut(item.key, ":")
	if err := p.store.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(size-offset),0) FROM receive_uploads WHERE target_key LIKE ?
		AND phase IN ('creating','receiving','queued','moving')`, volume+":%").Scan(&reserved); err != nil {
		return upload{}, err
	}
	if free < uint64(receiveReserve+reserved+size) {
		return upload{}, errReceiveDisk
	}
	u := upload{ID: rand.Text(), receiver: item.ID, generation: item.version, owner: owner, requestID: requestID, name: name, digest: digest, size: size,
		target: item.Target, targetKey: item.key, phase: "creating", touched: time.Now().UnixMilli()}
	_, err = p.store.db.ExecContext(ctx, `INSERT INTO receive_uploads(id,receiver,generation,owner,request_id,name,size,digest,target,target_key,touched)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, u.ID, u.receiver, u.generation, u.owner, u.requestID, u.name, u.size, u.digest, u.target, u.targetKey, u.touched)
	return u, err
}

type transferResponse struct {
	headers http.Header
	body    bytes.Buffer
	status  int
}

func (w *transferResponse) Header() http.Header { return w.headers }
func (w *transferResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *transferResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	return w.body.Write(body)
}

func (p *Service) tusUpload(w http.ResponseWriter, r *http.Request) {
	if !tusRequest(w, r) {
		return
	}
	if r.Method != http.MethodHead && !sameReceiveOrigin(w, r) {
		return
	}
	id := r.PathValue("upload")
	unlock := p.receive.lock(id)
	defer unlock()
	_, u, ok := p.ownedUpload(w, r)
	if !ok {
		return
	}
	if u.phase == "canceled" || u.phase == "expired" || u.phase == "revoked" || u.phase == "failed" {
		failed(w, errReceiveStale)
		return
	}
	if r.Method == http.MethodDelete {
		if u.phase == "done" {
			w.WriteHeader(204)
			return
		}
		if u.phase == "moving" {
			problem(w, 409, "文件正在保存，请稍后查看结果。")
			return
		}
		_, err := p.store.db.ExecContext(r.Context(), "UPDATE receive_uploads SET phase='canceled' WHERE id=?", u.ID)
		if err != nil {
			failed(w, err)
			return
		}
		p.receive.signal()
		w.WriteHeader(204)
		return
	}
	if u.phase == "done" || u.phase == "queued" || u.phase == "moving" {
		w.Header().Set("Upload-Offset", strconv.FormatInt(u.size, 10))
		w.Header().Set("Upload-Length", strconv.FormatInt(u.size, 10))
		if r.Method == http.MethodHead {
			w.WriteHeader(200)
		} else {
			problem(w, 409, "文件数据已上传。")
		}
		return
	}
	if u.phase != "receiving" {
		problem(w, 409, "上传任务还未准备好，请重试。")
		return
	}
	target, stage, err := u.roots()
	if err != nil {
		failed(w, err)
		return
	}
	defer target.Close()
	defer stage.Close()
	file, _, _, err := u.data(stage)
	if err != nil {
		failed(w, errReceiveTarget)
		return
	}
	file.Close()
	sidecar, sideInfo, _, sideErr := exactFile(stage, u.stage(), u.ID+".info")
	if sideErr != nil {
		failed(w, errReceiveTarget)
		return
	}
	sidecar.Close()
	if !sideInfo.Mode().IsRegular() {
		failed(w, errReceiveTarget)
		return
	}
	if r.Method == http.MethodPatch {
		if r.ContentLength <= 0 || r.ContentLength > receiveChunk {
			problem(w, 413, "上传分块不能超过 4 MiB。")
			return
		}
		if !p.receive.enter(u.owner) {
			w.Header().Set("Retry-After", "2")
			failed(w, errReceiveLimit)
			return
		}
		defer p.receive.leave(u.owner)
		free, err := p.receive.freeSpace(u.target)
		if err != nil {
			failed(w, translateDisk(err))
			return
		}
		if free < uint64(receiveReserve+r.ContentLength) {
			failed(w, errReceiveDisk)
			return
		}
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(time.Now().Add(60 * time.Second))
		defer controller.SetReadDeadline(time.Time{})
		r.Body = http.MaxBytesReader(w, r.Body, receiveChunk)
	}
	composer := tusd.NewStoreComposer()
	disk := filestore.New(u.stage())
	stored, err := disk.GetUpload(r.Context(), u.ID)
	if err != nil {
		failed(w, errReceiveTarget)
		return
	}
	info, err := stored.GetInfo(r.Context())
	if err != nil || info.Size != u.size || info.Storage[filestore.StorageKeyPath] != filepathForData(u) {
		failed(w, errReceiveTarget)
		return
	}
	disk.UseIn(composer)
	filelocker.New(u.stage()).UseIn(composer)
	handler, err := tusd.NewHandler(tusd.Config{BasePath: "/uploads/", StoreComposer: composer, MaxSize: maxUploadFileBytes,
		DisableTermination: true, DisableDownload: true, DisableConcatenation: true, Cors: &tusd.CorsConfig{Disable: true},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		failed(w, err)
		return
	}
	req := r.Clone(r.Context())
	req.URL.Path = "/" + u.ID
	req.URL.RawPath = ""
	out := &transferResponse{headers: make(http.Header)}
	handler.ServeHTTP(out, req)
	afterFile, after, _, err := u.data(stage)
	if err != nil {
		failed(w, errReceiveTarget)
		return
	}
	afterFile.Close()
	if after.Size() > u.size {
		failed(w, errReceiveDigest)
		return
	}
	if after.Size() != u.offset {
		// A disconnected client can still have written a partial PATCH.
		_, err = p.store.db.ExecContext(context.WithoutCancel(r.Context()), `UPDATE receive_uploads SET offset=?,
			touched=CASE WHEN ?>? THEN ? ELSE touched END WHERE id=? AND phase='receiving'`,
			after.Size(), after.Size(), u.offset, time.Now().UnixMilli(), u.ID)
		if err != nil {
			failed(w, err)
			return
		}
	}
	if _, ok := p.checkReceiver(w, r, true); !ok {
		return
	}
	latest, err := p.store.upload(r.Context(), u.ID)
	if err != nil {
		failed(w, err)
		return
	}
	if latest.phase != "receiving" {
		failed(w, errReceiveStale)
		return
	}
	for key, values := range out.headers {
		if key == "Cache-Control" {
			continue
		}
		w.Header()[key] = values
	}
	w.Header().Set("Upload-Expires", time.UnixMilli(latest.touched).Add(receiveTTL).UTC().Format(http.TimeFormat))
	if out.status == 0 {
		out.status = 500
	}
	if out.status == 500 && r.Method == http.MethodPatch {
		free, err := p.receive.freeSpace(u.target)
		if err == nil && free < uint64(receiveReserve+r.ContentLength) {
			failed(w, errReceiveDisk)
			return
		}
		problem(w, 503, "写入上传暂存文件失败，可以重试。")
		return
	}
	w.WriteHeader(out.status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(out.body.Bytes())
	}
}

func filepathForData(u upload) string { return u.stage() + string(os.PathSeparator) + u.ID }
