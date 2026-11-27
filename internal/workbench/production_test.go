package workbench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"shareportlite/internal/publish"
	"shareportlite/web"
)

func TestAllLocalRoutesRequireSessionAndOrigin(t *testing.T) {
	const origin = "http://127.0.0.1:9001"
	service, err := publish.Open(t.TempDir(), publish.Network{Address: func() string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	keys := &launchCredentials{}
	keys.add("local-start")
	stopped := false
	lan := newVisitorServer(4176)
	first, second := "http://10.0.0.8:4176", "http://192.168.1.8:4176"
	lan.update(serviceStatus{State: "ready", VisitorAddresses: []string{first, second}})
	router := localRoutes(origin, keys, testAssets(), lan.status, func(mux *http.ServeMux) {
		service.RegisterLocal(mux)
		registerLifecycle(mux, "", func() { stopped = true })
		lan.registerPreference(mux, service.SetPreferredVisitorIP)
	})
	call := func(method, path, from, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		req.Header.Set("Origin", from)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	for _, path := range []string{"/api/local/spaces", "/api/local/receivers", "/api/local/startup"} {
		if code := call("GET", path, origin, "", nil).Code; code != 401 {
			t.Fatalf("%s = %d", path, code)
		}
	}
	for _, path := range []string{"/api/local/filesystem/choose-files", "/api/local/filesystem/choose-directory", "/api/local/shutdown"} {
		if code := call("POST", path, origin, "", nil).Code; code != 401 {
			t.Fatalf("%s = %d", path, code)
		}
	}
	const preference = "/api/local/settings/visitor-address"
	const selected = `{"ip":"192.168.1.8"}`
	if code := call("PUT", preference, origin, selected, nil).Code; code != 401 {
		t.Fatalf("unauthenticated visitor preference returned %d", code)
	}
	res := call("POST", "/api/local/session", origin, "{\"bootstrap\":\"local-start\"}", nil)
	if res.Code != 204 {
		t.Fatal(res.Code, res.Body)
	}
	cookie := res.Result().Cookies()[0]
	if code := call("PUT", preference, "http://other", selected, cookie).Code; code != 403 {
		t.Fatalf("cross-origin visitor preference returned %d", code)
	}
	if code := call("PUT", preference, origin, `{"ip":"192.168.1.3"}`, cookie).Code; code != 409 {
		t.Fatalf("unlisted visitor address returned %d", code)
	}
	if code := call("PUT", preference, origin, selected, cookie).Code; code != 200 || lan.status().VisitorAddress != second {
		t.Fatalf("visitor address selection returned %d, address %q", code, lan.status().VisitorAddress)
	}
	if ip, err := service.PreferredVisitorIP(t.Context()); ip != "192.168.1.8" || err != nil {
		t.Fatalf("stored preference = %q: %v", ip, err)
	}
	lan.update(serviceStatus{State: "ready", VisitorAddresses: []string{first}})
	if status := lan.status(); status.VisitorAddress != first || status.PreferredVisitorIP != "192.168.1.8" {
		t.Fatalf("visitor address fallback = %+v", status)
	}
	lan.update(serviceStatus{State: "ready", VisitorAddresses: []string{first, "http://192.168.1.8:4177"}})
	if got := lan.status().VisitorAddress; got != "http://192.168.1.8:4177" {
		t.Fatalf("reconnected visitor address = %q", got)
	}
	if code := call("PUT", preference, origin, `{"ip":""}`, cookie).Code; code != 200 || lan.status().VisitorAddress != first {
		t.Fatalf("auto visitor preference returned %d, address %q", code, lan.status().VisitorAddress)
	}
	if code := call("POST", "/api/local/spaces", "http://other", "{}", cookie).Code; code != 403 {
		t.Fatal(code)
	}
	if code := call("POST", "/api/local/filesystem/choose-directory", "http://other", "", cookie).Code; code != 403 {
		t.Fatalf("cross-origin directory picker returned %d", code)
	}
	if code := call("POST", "/api/local/spaces", origin, "{\"name\":\"authorized\"}", cookie).Code; code != 201 {
		t.Fatal(code)
	}
	keys.add("reopened")
	if code := call("POST", "/api/local/session", origin, "{\"bootstrap\":\"reopened\"}", nil).Code; code != 204 {
		t.Fatal(code)
	}
	if code := call("GET", "/api/local/spaces", origin, "", cookie).Code; code != 200 {
		t.Fatal(code)
	}
	if code := call("PUT", "/api/local/settings", origin, "{}", cookie).Code; code != 404 {
		t.Fatalf("removed network settings returned %d", code)
	}
	if code := call("POST", "/api/local/shutdown", "http://other", "", cookie).Code; code != 403 || stopped {
		t.Fatalf("cross-origin shutdown returned %d, stopped=%t", code, stopped)
	}
	if code := call("POST", "/api/local/shutdown", origin, "", cookie).Code; code != 202 || !stopped {
		t.Fatalf("authorized shutdown returned %d, stopped=%t", code, stopped)
	}
}

func TestVisitorURLsWithoutAdapterSelection(t *testing.T) {
	var addresses []net.Addr
	for _, text := range []string{"127.0.0.1/8", "198.18.0.1/30", "192.168.1.8/24", "10.0.0.8/16", "192.168.1.8/24", "fe80::2/64"} {
		ip, network, err := net.ParseCIDR(text)
		if err != nil {
			t.Fatal(err)
		}
		network.IP = ip
		addresses = append(addresses, network)
	}
	want := []string{"http://10.0.0.8:4176", "http://192.168.1.8:4176", "http://198.18.0.1:4176"}
	if actual := visitorURLs(addresses, 4176); !slices.Equal(actual, want) {
		t.Fatal(actual)
	}
	if actual := visitorURLs(nil, 4176); !slices.Equal(actual, []string{"http://127.0.0.1:4176"}) {
		t.Fatal(actual)
	}
}

func TestWildcardVisitorUsesDestinationIPv4(t *testing.T) {
	routes := http.NewServeMux()
	routes.HandleFunc("GET /s/sample", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	router := allIPv4Visitor(routes)
	for _, test := range []struct {
		ip, host, path string
		status         int
	}{
		{"192.168.1.8", "192.168.1.8:4176", "/s/sample", 204},
		{"10.8.0.2", "10.8.0.2:4176", "/s/sample", 204},
		{"10.8.0.2", "10.8.0.2:4176", "/api/local/status", 404},
		{"10.8.0.2", "192.168.1.8:4176", "/s/sample", 403},
		{"10.8.0.2", "wrong.test:4176", "/s/sample", 403},
	} {
		req := httptest.NewRequest("GET", "http://"+test.host+test.path, nil)
		req.RemoteAddr = "172.30.0.2:12345"
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(test.ip), Port: 4176}))
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != test.status {
			t.Fatalf("%s %s got %d, want %d", test.host, test.path, res.Code, test.status)
		}
	}
}

func TestSecondInstanceReopensExistingWorkbench(t *testing.T) {
	dir := t.TempDir()
	pipe, opened, err := workbenchPipe(t.Context(), dir, false)
	if err != nil || opened {
		t.Fatalf("first instance: %v %v", opened, err)
	}
	called := make(chan struct{}, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		handleControl(t.Context(), pipe, func() error { called <- struct{}{}; return nil }, func() {})
	}()
	defer func() { _ = pipe.Close(); <-ended }()
	second, opened, err := workbenchPipe(t.Context(), dir, false)
	if second != nil {
		second.Close()
	}
	if err != nil || !opened {
		t.Fatalf("second instance: %v %v", opened, err)
	}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("existing process did not receive reopen request")
	}
}

func TestDesktopTrayOpensAuthenticatedWorkbenchAndStopsService(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	visitor := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	type desktopActions struct{ open, quit func() }
	actions := make(chan desktopActions, 2)
	launched := make(chan string, 2)
	cleaned := make(chan struct{})
	options := Options{DataDir: dir, LANPort: port, Background: true}
	options.DesktopReady = func(open, quit func()) (func(), error) {
		actions <- desktopActions{open: open, quit: quit}
		return func() { close(cleaned) }, nil
	}
	openBrowser := func(address string) error {
		launched <- address
		return nil
	}
	exited := make(chan error, 1)
	go func() { exited <- RunProduction(ctx, options, web.Assets(), openBrowser, io.Discard) }()
	var tray desktopActions
	select {
	case tray = <-actions:
	case err := <-exited:
		t.Fatalf("service exited before the tray was available: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("tray was not initialized")
	}
	second := options
	second.DesktopReady = func(open, quit func()) (func(), error) {
		actions <- desktopActions{open: open, quit: quit}
		return nil, nil
	}
	duplicateCtx, cancelDuplicate := context.WithTimeout(ctx, 5*time.Second)
	err = RunProduction(duplicateCtx, second, web.Assets(), openBrowser, io.Discard)
	cancelDuplicate()
	if err != nil {
		t.Fatalf("repeat background launch: %v", err)
	}
	select {
	case <-actions:
		t.Fatal("duplicate instance initialized a tray")
	case address := <-launched:
		t.Fatalf("background launch opened the browser at %s", address)
	default:
	}
	client := &http.Client{Timeout: time.Second}
	var origin string
	var firstToken string
	for range 2 {
		tray.open()
		var address string
		select {
		case address = <-launched:
		default:
			t.Fatal("tray action did not open the browser")
		}
		parsed, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		origin = parsed.Scheme + "://" + parsed.Host
		token, present := strings.CutPrefix(parsed.Fragment, "bootstrap=")
		if !present || token == "" || token == firstToken {
			t.Fatal("tray open did not issue a fresh bootstrap token")
		}
		firstToken = token
		body, err := json.Marshal(map[string]string{"bootstrap": token})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/local/session", strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", origin)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent || len(response.Cookies()) != 1 {
			t.Fatalf("tray open failed to authenticate: status %d", response.StatusCode)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", visitor, time.Second)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("visitor did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	tray.quit()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("tray quit did not stop the service")
	}
	select {
	case <-cleaned:
	default:
		t.Fatal("tray cleanup did not run")
	}
	for _, address := range []string{strings.TrimPrefix(origin, "http://"), visitor} {
		if conn, err := net.DialTimeout("tcp4", address, time.Second); err == nil {
			conn.Close()
			t.Errorf("listener still open at %s", address)
		}
	}
}

func TestDesktopTrayFailureLeavesWorkbenchAvailable(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	launched := make(chan string, 1)
	exited := make(chan error, 1)
	options := Options{DataDir: dir, DesktopReady: func(func(), func()) (func(), error) {
		return nil, errors.New("tray unavailable")
	}}
	go func() {
		exited <- RunProduction(ctx, options, web.Assets(), func(address string) error {
			launched <- address
			return nil
		}, io.Discard)
	}()
	select {
	case address := <-launched:
		response, err := (&http.Client{Timeout: time.Second}).Get(address)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("workbench returned %d", response.StatusCode)
		}
	case err := <-exited:
		t.Fatalf("tray failure stopped the workbench: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("workbench did not launch")
	}
	if err := StopProfile(ctx, dir, false); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(dir, "logs", "service.log"))
	if err != nil || !strings.Contains(string(log), "operation=tray-init code=failed") {
		t.Fatalf("tray failure not logged: %s (%v)", log, err)
	}
}

func TestUpgradeQuiescesProfileAndBacksUpDatabase(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	launched := make(chan string, 1)
	exited := make(chan error, 1)
	go func() {
		exited <- RunProduction(ctx, Options{DataDir: dir}, web.Assets(), func(address string) error {
			launched <- address
			return nil
		}, io.Discard)
	}()
	var address string
	select {
	case address = <-launched:
	case err := <-exited:
		t.Fatalf("service exited early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("workbench did not start")
	}
	if err := StopProfile(ctx, dir, true); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err != nil {
		t.Fatal(err)
	}
	if response, err := (&http.Client{Timeout: time.Second}).Get(address); err == nil {
		response.Body.Close()
		t.Fatal("workbench still accepts connections")
	}
	backup, err := sql.Open("sqlite", filepath.Join(dir, "shareport-before-upgrade.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	var version int
	if err := backup.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatalf("backup schema version %d: %v", version, err)
	}
	if err := backup.Close(); err != nil {
		t.Fatal(err)
	}
	if err := StopProfile(ctx, dir, true); err != nil {
		t.Fatalf("refresh existing backup: %v", err)
	}
}

func TestUpgradeRefusesRunningLegacyProfile(t *testing.T) {
	dir := t.TempDir()
	pipe, _, err := workbenchPipe(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	go func() {
		conn, err := pipe.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var request [5]byte
		_, _ = io.ReadFull(conn, request[:])
		// Older builds did not acknowledge any command other than open.
	}()
	if err := StopProfile(t.Context(), dir, true); !errors.Is(err, ErrLegacyProcess) {
		t.Fatalf("legacy profile returned %v", err)
	}
}

func TestBrowserFixture(t *testing.T) {
	dir := os.Getenv("SHAREPORT_BROWSER_FIXTURE")
	if dir == "" {
		t.Skip("started by the Playwright runner")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
	open := func(address string) error {
		fmt.Println("BROWSER_FIXTURE", address)
		return nil
	}
	port, _ := strconv.Atoi(os.Getenv("SHAREPORT_BROWSER_LAN_PORT"))
	openFixture := publish.Open
	if runtime.GOOS == "darwin" {
		// The same isolated profile must decrypt its test links after a cold restart.
		tokens := publish.EncryptedTokens(func(bool) ([32]byte, error) {
			return sha256.Sum256([]byte("browser fixture: " + dir)), nil
		})
		openFixture = func(path string, network publish.Network) (*publish.Service, error) {
			return publish.OpenWithTokenProtection(path, network, tokens)
		}
	}
	err := runProduction(ctx, Options{DataDir: dir, LANPort: port}, web.Assets(), open, io.Discard, openFixture)
	if err != nil {
		t.Fatal(err)
	}
}
