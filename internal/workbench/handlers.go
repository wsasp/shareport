package workbench

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const sessionCookie = "shareport_lite_local"

type launchCredentials struct {
	sync.Mutex
	pending map[string]time.Time
	token   string
	expires time.Time
}

func (c *launchCredentials) add(token string) string {
	c.Lock()
	defer c.Unlock()
	if c.pending == nil {
		c.pending = make(map[string]time.Time)
	}
	for key, expiry := range c.pending {
		if time.Now().After(expiry) || len(c.pending) >= 16 {
			delete(c.pending, key)
		}
	}
	c.pending[token] = time.Now().Add(5 * time.Minute)
	return token
}

func localHandler(origin, bootstrap string, assets fs.FS, status func() serviceStatus) http.Handler {
	credentials := &launchCredentials{}
	credentials.add(bootstrap)
	return localRoutes(origin, credentials, assets, status, nil)
}

func localRoutes(origin string, credentials *launchCredentials, assets fs.FS, status func() serviceStatus, register func(*http.ServeMux)) http.Handler {
	const lifetime = 8 * time.Hour
	expectedHost := strings.TrimPrefix(origin, "http://")
	cookieName := sessionCookie
	if register != nil {
		// HTTP cookies share a host across ports. Independent workbenches
		// can run side by side without overwriting each other's sessions.
		if _, port, err := net.SplitHostPort(expectedHost); err == nil {
			cookieName += "_" + port
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/local/session", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != origin {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		var request struct {
			Bootstrap string `json:"bootstrap"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		credentials.Lock()
		defer credentials.Unlock()
		expiry := credentials.pending[request.Bootstrap]
		if expiry.IsZero() || time.Now().After(expiry) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		delete(credentials.pending, request.Bootstrap)
		if credentials.token == "" || time.Now().After(credentials.expires) {
			credentials.token = rand.Text()
		}
		credentials.expires = time.Now().Add(lifetime)
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: credentials.token, Path: "/api/local/",
			MaxAge: int(lifetime.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/local/status", func(w http.ResponseWriter, r *http.Request) {
		writeServiceStatus(w, status())
	})
	if register != nil {
		register(mux)
	}
	mux.Handle("GET /{$}", http.FileServerFS(assets))
	if register != nil {
		mux.HandleFunc("GET /inbox", func(w http.ResponseWriter, r *http.Request) {
			copy := r.Clone(r.Context())
			copy.URL.Path = "/"
			http.FileServerFS(assets).ServeHTTP(w, copy)
		})
	}
	mux.Handle("GET /assets/", http.FileServerFS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w)
		if r.Host != expectedHost {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/local/") && !(r.URL.Path == "/api/local/session" && r.Method == http.MethodPost) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != origin {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			cookie, err := r.Cookie(cookieName)
			credentials.Lock()
			authorized := err == nil && credentials.token != "" && time.Now().Before(credentials.expires) &&
				subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(credentials.token)) == 1
			credentials.Unlock()
			if !authorized {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func writeServiceStatus(w http.ResponseWriter, status serviceStatus) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	status.Platform = runtime.GOOS
	_ = json.NewEncoder(w).Encode(status)
}

var sharePage = template.Must(template.New("share").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>云桥lite · 文件下载</title>
  <link rel="stylesheet" href="/visitor.css">
</head>
<body>
  <main><p>云桥lite · 局域网分享</p><h1>{{.Name}}</h1>
    <a href="{{.Download}}">下载文件</a>
  </main>
</body>
</html>`))

const visitorCSS = `html{color-scheme:light;background:#f3f3ef;font:1rem "Segoe UI",system-ui,sans-serif}
body{margin:0;color:#181918}main{width:min(100% - 40px,640px);margin:12vh auto}p{color:#484c46}
h1{font-size:clamp(1.75rem,6vw,3rem);margin:0 0 24px;overflow-wrap:anywhere}
a{display:inline-block;padding:12px 16px;background:#243af1;color:white;border-radius:4px;text-decoration:none;font-weight:600}
a:focus-visible{outline:3px solid #181918;outline-offset:3px}`

func visitorHandler(host, token string, subnet netip.Prefix, file *os.File) http.Handler {
	mux := http.NewServeMux()
	name := filepath.Base(file.Name())
	mux.HandleFunc("GET /s/{token}", func(w http.ResponseWriter, r *http.Request) {
		if !validLink(w, r, token) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = sharePage.Execute(w, struct{ Name, Download string }{name, "/s/" + token + "/download"})
	})
	mux.HandleFunc("GET /s/{token}/download", func(w http.ResponseWriter, r *http.Request) {
		if !validLink(w, r, token) {
			return
		}
		info, err := file.Stat()
		if err != nil {
			http.Error(w, "File unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		http.ServeContent(w, r, name, info.ModTime(), io.NewSectionReader(file, 0, info.Size()))
	})
	mux.HandleFunc("GET /visitor.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = io.WriteString(w, visitorCSS)
	})
	return visitorBoundary(host, subnet, mux)
}

func visitorBoundary(host string, subnet netip.Prefix, routes http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w)
		remote, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !subnet.Contains(remote.Addr().Unmap()) || r.Host != host {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		routes.ServeHTTP(w, r)
	})
}

func validLink(w http.ResponseWriter, r *http.Request, token string) bool {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), []byte(token)) == 1 {
		return true
	}
	http.NotFound(w, r)
	return false
}

func secureHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
}
