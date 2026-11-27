package publish

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	guestCookie = "shareport_lite_guest"
	guestTTL    = 8 * time.Hour
	saltSize    = 16
)

type guestSession struct {
	space   string
	version int64
	expires time.Time
}
type attemptWindow struct {
	count   int
	expires time.Time
}

type access struct {
	mu       sync.Mutex
	sessions map[string]guestSession
	attempts map[string]attemptWindow
	inFlight int
}

func hashPassword(password string) ([]byte, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return append(salt, passwordKey(password, salt)...), nil
}

func passwordKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
}

func (a *access) enter(space, ip string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, attempt := range a.attempts {
		if !now.Before(attempt.expires) {
			delete(a.attempts, key)
		}
	}
	global, client := space, space+"/"+ip
	if a.inFlight >= 2 || a.attempts[client].count >= 5 || a.attempts[global].count >= 30 {
		return false
	}
	for _, key := range []string{global, client} {
		attempt := a.attempts[key]
		if attempt.count == 0 {
			attempt.expires = now.Add(time.Minute)
		}
		attempt.count++
		a.attempts[key] = attempt
	}
	a.inFlight++
	return true
}

func (a *access) leave(space, ip string, success bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inFlight--
	if success {
		for _, key := range []string{space, space + "/" + ip} {
			attempt := a.attempts[key]
			if attempt.count > 0 {
				attempt.count--
				a.attempts[key] = attempt
			}
		}
	}
}

func (a *access) mint(p space, now time.Time) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	for token, s := range a.sessions {
		if !now.Before(s.expires) {
			delete(a.sessions, token)
		}
	}
	token := rand.Text()
	a.sessions[token] = guestSession{p.ID, p.version, now.Add(guestTTL)}
	return token
}

func (a *access) authorized(r *http.Request, p space) bool {
	if !p.Protected {
		return true
	}
	return a.hasCookie(r, guestCookie, p.ID, p.version)
}

func (a *access) hasCookie(r *http.Request, name, id string, version int64) bool {
	cookie, err := r.Cookie(name)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[cookie.Value]
	return ok && s.space == id && s.version == version && time.Now().Before(s.expires)
}

func (a *access) revoke(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for token, session := range a.sessions {
		if session.space == id {
			delete(a.sessions, token)
		}
	}
	for key := range a.attempts {
		if key == id || strings.HasPrefix(key, id+"/") {
			delete(a.attempts, key)
		}
	}
}

func (p *Service) lookup(w http.ResponseWriter, r *http.Request) (space, bool) {
	token := r.PathValue("token")
	if !validToken(token) {
		failed(w, errMissing)
		return space{}, false
	}
	item, err := p.store.byToken(r.Context(), token)
	if err != nil {
		failed(w, err)
		return space{}, false
	}
	if !item.Running {
		problem(w, 410, "发布者已停止此空间。")
		return space{}, false
	}
	return item, true
}

func (p *Service) checked(w http.ResponseWriter, r *http.Request) (space, bool) {
	item, ok := p.lookup(w, r)
	if !ok {
		return space{}, false
	}
	if !p.guest.authorized(r, item) {
		problem(w, 401, "请输入空间密码。")
		return space{}, false
	}
	return item, true
}

func (p *Service) Visitor(assets fs.FS) (http.Handler, error) {
	index, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /assets/", http.FileServerFS(assets))
	p.registerReceiveGuest(mux, index)
	mux.HandleFunc("GET /s/{token}", func(w http.ResponseWriter, r *http.Request) {
		token := r.PathValue("token")
		if !validToken(token) {
			http.NotFound(w, r)
			return
		}
		space, err := p.store.byToken(r.Context(), token)
		if err != nil && !errors.Is(err, errMissing) {
			failed(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if errors.Is(err, errMissing) {
			w.WriteHeader(404)
		} else if !space.Running {
			w.WriteHeader(410)
		}
		if r.Method != "HEAD" {
			_, _ = w.Write(index)
		}
	})
	mux.HandleFunc("GET /api/share/{token}", p.guestInfo)
	mux.HandleFunc("POST /api/share/{token}/session", p.verifyPassword)
	mux.HandleFunc("GET /api/share/{token}/nodes", p.guestNodes)
	mux.HandleFunc("GET /api/share/{token}/nodes/{node}/download", p.original(p.guestFile))
	mux.HandleFunc("GET /api/share/{token}/nodes/{node}/preview", p.preview(p.guestFile))
	mux.HandleFunc("GET /api/share/{token}/nodes/{node}/preview/{page}", p.preview(p.guestFile))
	return mux, nil
}

func validToken(token string) bool {
	if len(token) < 26 || len(token) > 128 {
		return false
	}
	for _, r := range token {
		if (r < 'A' || r > 'Z') && (r < '2' || r > '7') {
			return false
		}
	}
	return true
}

func (p *Service) guestInfo(w http.ResponseWriter, r *http.Request) {
	item, ok := p.checked(w, r)
	if !ok {
		return
	}
	respond(w, 200, struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}{item.Name, item.Description})
}

func (p *Service) verifyPassword(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "http://"+r.Host {
		problem(w, 403, "此请求的来源无效。")
		return
	}
	item, ok := p.lookup(w, r)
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
	if !item.Protected {
		w.WriteHeader(204)
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		problem(w, 403, "此请求的来源无效。")
		return
	}
	if !p.guest.enter(item.ID, ip, time.Now()) {
		w.Header().Set("Retry-After", "60")
		problem(w, 429, "验证次数过多，请稍后再试。")
		return
	}
	valid := len(item.password) == saltSize+32 &&
		subtle.ConstantTimeCompare(item.password[saltSize:], passwordKey(input.Password, item.password[:saltSize])) == 1
	p.guest.leave(item.ID, ip, valid)
	if !valid {
		problem(w, 401, "密码不正确。")
		return
	}
	latest, ok := p.lookup(w, r)
	if !ok {
		return
	}
	if latest.version != item.version {
		problem(w, 401, "访问设置已变化，请重新验证。")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: guestCookie, Value: p.guest.mint(item, time.Now()), Path: "/api/share/" + r.PathValue("token"),
		MaxAge: int(guestTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(204)
}

func (p *Service) guestNodes(w http.ResponseWriter, r *http.Request) {
	item, ok := p.checked(w, r)
	if !ok {
		return
	}
	view, err := p.browse(r.Context(), item.ID, r.URL.Query().Get("parent"), r.URL.Query().Get("q"), false)
	if err != nil {
		failed(w, err)
		return
	}
	respond(w, 200, view)
}

func (p *Service) guestFile(w http.ResponseWriter, r *http.Request, permission int) (node, *os.File, os.FileInfo, fileStamp, bool) {
	item, ok := p.checked(w, r)
	if !ok {
		return node{}, nil, nil, fileStamp{}, false
	}
	n, err := p.resolve(r.Context(), item.ID, r.PathValue("node"))
	if err != nil {
		failed(w, err)
		return node{}, nil, nil, fileStamp{}, false
	}
	if n.Kind != "file" || n.Permissions&visible == 0 {
		failed(w, errMissing)
		return node{}, nil, nil, fileStamp{}, false
	}
	if n.Permissions&permission == 0 {
		problem(w, 403, "发布者未开放此操作。")
		return node{}, nil, nil, fileStamp{}, false
	}
	return p.readableFile(w, n)
}

func (p *Service) localFile(w http.ResponseWriter, r *http.Request, _ int) (node, *os.File, os.FileInfo, fileStamp, bool) {
	n, err := p.resolve(r.Context(), r.PathValue("space"), r.PathValue("node"))
	if err != nil || n.Kind != "file" {
		if err == nil {
			err = errMissing
		}
		failed(w, err)
		return node{}, nil, nil, fileStamp{}, false
	}
	return p.readableFile(w, n)
}

func (p *Service) readableFile(w http.ResponseWriter, n node) (node, *os.File, os.FileInfo, fileStamp, bool) {
	f, info, stamp, err := p.openNode(n)
	if err != nil {
		failed(w, err)
		return node{}, nil, nil, fileStamp{}, false
	}
	return n, f, info, stamp, true
}

type authorizeFile func(http.ResponseWriter, *http.Request, int) (node, *os.File, os.FileInfo, fileStamp, bool)

func (p *Service) original(open authorizeFile) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, file, info, _, ok := open(w, r, download)
		if !ok {
			return
		}
		defer file.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
		http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	}
}

func (p *Service) preview(open authorizeFile) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, file, info, stamp, ok := open(w, r, preview)
		if !ok {
			return
		}
		defer file.Close()
		format := previewFormat(info.Name())
		if format == "" {
			problem(w, 415, "暂不支持此文件格式的预览。")
			return
		}
		page := -1
		if raw := r.PathValue("page"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > 1_000_000 {
				failed(w, errMissing)
				return
			}
			page = value - 1
		}
		if format != "pdf" && page > 0 {
			failed(w, errMissing)
			return
		}
		result, err := p.renderer.render(r.Context(), file, info, stamp, format, page)
		if err != nil {
			if errors.Is(err, errMissing) {
				failed(w, err)
			} else {
				problem(w, 422, "文件无法预览，可能损坏、已加密或超过预览限制。")
			}
			return
		}
		// Rendering can take longer than an authorization change or a source replacement.
		latest, current, currentInfo, currentStamp, ok := open(w, r, preview)
		if !ok {
			return
		}
		current.Close()
		if latest.ID != n.ID || currentStamp != stamp || currentInfo.Size() != info.Size() {
			problem(w, 409, "源文件已更新，请重试。")
			return
		}
		if page == -1 {
			respond(w, 200, struct {
				Pages int `json:"pages"`
			}{result.pages})
			return
		}
		w.Header().Set("Content-Type", result.contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(result.data)))
		if r.Method != "HEAD" {
			_, _ = w.Write(result.data)
		}
	}
}
