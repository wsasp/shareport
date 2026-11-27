package workbench

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var ReleaseVersion = "development"

var errStartupApproval = errors.New("请在系统设置中批准登录启动。")

type startupStatus struct {
	Available        bool `json:"available"`
	Enabled          bool `json:"enabled"`
	RequiresApproval bool `json:"requiresApproval,omitempty"`
}

func registerLifecycle(mux *http.ServeMux, command string, stop func()) {
	writeStatus := func(w http.ResponseWriter) {
		status, err := readStartup(command)
		if err != nil {
			lifecycleError(w, 500, "无法读取登录启动设置。")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(status)
	}
	mux.HandleFunc("GET /api/local/startup", func(w http.ResponseWriter, _ *http.Request) { writeStatus(w) })
	mux.HandleFunc("PUT /api/local/startup", func(w http.ResponseWriter, r *http.Request) {
		if command == "" {
			lifecycleError(w, 409, "请从已安装的云桥lite打开登录启动设置。")
			return
		}
		var request struct{ Enabled *bool }
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || request.Enabled == nil || decoder.Decode(new(any)) != io.EOF {
			lifecycleError(w, 400, "登录启动设置无效。")
			return
		}
		if err := setStartup(command, *request.Enabled); err != nil && !errors.Is(err, errStartupApproval) {
			lifecycleError(w, 500, "无法保存登录启动设置。")
			return
		}
		writeStatus(w)
	})
	mux.HandleFunc("POST /api/local/shutdown", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"stopping":true}`)
		stop()
	})
}

func lifecycleError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Message string `json:"message"`
	}{message})
}

func writeServiceEvent(dir, operation, code string) {
	folder := filepath.Join(dir, "logs")
	if os.MkdirAll(folder, 0700) != nil {
		return
	}
	path := filepath.Join(folder, "service.log")
	if info, err := os.Stat(path); err == nil && info.Size() >= 1<<20 {
		if os.Rename(path, path+".1") != nil {
			return
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	// Callers supply fixed operation names and status codes, never raw errors.
	_, _ = fmt.Fprintf(file, "%s version=%s operation=%s code=%s\n", time.Now().UTC().Format(time.RFC3339), ReleaseVersion, operation, code)
}
