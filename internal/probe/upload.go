package probe

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tus/tusd/v2/pkg/filelocker"
	"github.com/tus/tusd/v2/pkg/filestore"
	tusd "github.com/tus/tusd/v2/pkg/handler"
	"golang.org/x/exp/slog"
)

const (
	uploadSize  = 16 << 20
	firstOffset = 4 << 20
	workerKey   = "SHAREPORT_LITE_UPLOAD_PROBE_KEY"
)

type UploadResult struct {
	Volume         string `json:"volume"`
	Size           int    `json:"size"`
	RestoredOffset int    `json:"restoredOffset"`
	StaleStatus    int    `json:"staleStatus"`
	SHA256         string `json:"sha256"`
	DurationMS     int64  `json:"durationMs"`
}

func RestartUpload(ctx context.Context, directory string) (UploadResult, error) {
	start := time.Now()
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return UploadResult{}, fmt.Errorf("resolve probe directory: %w", err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return UploadResult{}, err
	}
	staging, err := os.MkdirTemp(root, "shareport-probe-")
	if err != nil {
		return UploadResult{}, err
	}
	if !strings.EqualFold(filepath.Dir(staging), root) {
		return UploadResult{}, errors.New("probe staging directory is outside its requested parent")
	}
	defer os.RemoveAll(staging)

	payload := make([]byte, uploadSize)
	rand.Read(payload)
	digest := sha256.Sum256(payload)
	key := rand.Text()
	first, err := startWorker(ctx, staging, "127.0.0.1:0", key)
	if err != nil {
		return UploadResult{}, err
	}
	defer first.stop()

	client := &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableKeepAlives: true},
	}
	request := uploadClient{client: client, key: key}
	headers, err := request.send(ctx, http.MethodPost, first.base+"/uploads/", nil,
		map[string]string{"Upload-Length": strconv.Itoa(uploadSize)}, http.StatusCreated)
	if err != nil {
		return UploadResult{}, err
	}
	uploadURL, err := url.Parse(headers.Get("Location"))
	if err != nil || uploadURL.Scheme != "http" || uploadURL.Host != first.address ||
		!strings.HasPrefix(uploadURL.Path, "/uploads/") || uploadURL.Query().Encode() != "" || uploadURL.Fragment != "" {
		return UploadResult{}, errors.New("unexpected local upload URL")
	}
	id := path.Base(uploadURL.Path)
	if id == "." || id == "/" || uploadURL.Path != "/uploads/"+id {
		return UploadResult{}, errors.New("unexpected upload identifier")
	}

	headers, err = request.patch(ctx, uploadURL.String(), payload[:firstOffset], 0, http.StatusNoContent)
	if err != nil {
		return UploadResult{}, err
	}
	if err := checkOffset(headers, firstOffset); err != nil {
		return UploadResult{}, err
	}
	first.stop()

	second, err := startWorker(ctx, staging, first.address, key)
	if err != nil {
		return UploadResult{}, fmt.Errorf("restart upload server: %w", err)
	}
	defer second.stop()
	headers, err = request.send(ctx, http.MethodHead, uploadURL.String(), nil, nil, http.StatusOK)
	if err != nil {
		return UploadResult{}, err
	}
	if err := checkOffset(headers, firstOffset); err != nil {
		return UploadResult{}, err
	}

	if _, err := request.patch(ctx, uploadURL.String(), payload[:1], 0, http.StatusConflict); err != nil {
		return UploadResult{}, err
	}
	headers, err = request.patch(ctx, uploadURL.String(), payload[firstOffset:], firstOffset, http.StatusNoContent)
	if err != nil {
		return UploadResult{}, err
	}
	if err := checkOffset(headers, uploadSize); err != nil {
		return UploadResult{}, err
	}
	upload, err := filestore.New(staging).GetUpload(ctx, id)
	if err != nil {
		return UploadResult{}, err
	}
	reader, err := upload.GetReader(ctx)
	if err != nil {
		return UploadResult{}, err
	}
	defer reader.Close()
	final := sha256.New()
	size, err := io.Copy(final, reader)
	if err != nil {
		return UploadResult{}, err
	}
	if size != uploadSize || !bytes.Equal(final.Sum(nil), digest[:]) {
		return UploadResult{}, errors.New("resumed upload differs from the original payload")
	}
	return UploadResult{
		Volume: filepath.VolumeName(root), Size: uploadSize, RestoredOffset: firstOffset,
		StaleStatus: http.StatusConflict, SHA256: hex.EncodeToString(digest[:]), DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

type uploadClient struct {
	client *http.Client
	key    string
}

func (u uploadClient) patch(ctx context.Context, target string, body []byte, offset, want int) (http.Header, error) {
	return u.send(ctx, http.MethodPatch, target, body, map[string]string{
		"Content-Type": "application/offset+octet-stream", "Upload-Offset": strconv.Itoa(offset),
	}, want)
}

func (u uploadClient) send(ctx context.Context, method, target string, body []byte, headers map[string]string, want int) (http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+u.key)
	request.Header.Set("Tus-Resumable", "1.0.0")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := u.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, fmt.Errorf("%s returned %d, expected %d: %s", method, response.StatusCode, want, detail)
	}
	return response.Header, nil
}

func checkOffset(headers http.Header, want int) error {
	if actual := headers.Get("Upload-Offset"); actual != strconv.Itoa(want) {
		return fmt.Errorf("upload offset is %q, expected %d", actual, want)
	}
	return nil
}

type worker struct {
	address string
	base    string
	cmd     *exec.Cmd
}

func startWorker(ctx context.Context, directory, address, key string) (*worker, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, executable, "_upload-worker", directory, address)
	cmd.Env = append(os.Environ(), workerKey+"="+key)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	result := &worker{cmd: cmd}
	line, err := bufio.NewReader(pipe).ReadString('\n')
	if err != nil {
		result.stop()
		return nil, fmt.Errorf("read upload worker listener: %w", err)
	}
	ready, err := netip.ParseAddrPort(strings.TrimSpace(line))
	if err != nil || ready.Addr().String() != "127.0.0.1" || ready.Port() == 0 {
		result.stop()
		return nil, errors.New("invalid upload worker listener")
	}
	result.address, result.base = ready.String(), "http://"+ready.String()
	return result, nil
}

func (w *worker) stop() {
	if w.cmd != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
		w.cmd = nil
	}
}

func ServeUploadWorker(directory, address string, output io.Writer) error {
	key := os.Getenv(workerKey)
	endpoint, err := netip.ParseAddrPort(address)
	if key == "" || err != nil || endpoint.Addr().String() != "127.0.0.1" {
		return errors.New("upload worker requires an authenticated loopback probe")
	}

	composer := tusd.NewStoreComposer()
	filestore.New(directory).UseIn(composer)
	filelocker.New(directory).UseIn(composer)
	handler, err := tusd.NewHandler(tusd.Config{
		BasePath: "/uploads/", StoreComposer: composer, MaxSize: uploadSize,
		DisableDownload: true, DisableConcatenation: true, Cors: &tusd.CorsConfig{Disable: true},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	fmt.Fprintln(output, listener.Addr())

	mux := http.NewServeMux()
	mux.Handle("/uploads/", http.StripPrefix("/uploads/", handler))
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != listener.Addr().String() || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})}
	return server.Serve(listener)
}
