package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestWorkbenchSessionAndHost(t *testing.T) {
	const origin = "http://127.0.0.1:9001"
	local := localHandler(origin, "single-use-secret", testAssets(), func() serviceStatus {
		return serviceStatus{State: "paused"}
	})
	test := func(method, url, requestOrigin, body string, cookie *http.Cookie, code int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Origin", requestOrigin)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		local.ServeHTTP(res, req)
		if res.Code != code {
			t.Fatalf("%s %s: status %d, want %d", method, url, res.Code, code)
		}
		return res
	}

	test(http.MethodGet, "http://other.test/api/local/status", "", "", nil, http.StatusForbidden)
	test(http.MethodGet, origin+"/api/local/status", "", "", nil, http.StatusUnauthorized)
	body := `{"bootstrap":"single-use-secret"}`
	test(http.MethodPost, origin+"/api/local/session", "http://other.test", body, nil, http.StatusForbidden)
	res := test(http.MethodPost, origin+"/api/local/session", origin, body, nil, http.StatusNoContent)
	cookies := res.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected local session cookies: %v", cookies)
	}
	test(http.MethodPost, origin+"/api/local/session", origin, body, nil, http.StatusUnauthorized)
	res = test(http.MethodGet, origin+"/api/local/status", "", "", cookies[0], http.StatusOK)
	var status serviceStatus
	if err := json.Unmarshal(res.Body.Bytes(), &status); err != nil || status.State != "paused" {
		t.Fatalf("status response %q: %v", res.Body.String(), err)
	}
}

func TestRunStartsWorkbenchAndIssuesBootstrap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	browser := make(chan string, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Options{}, testAssets(), func(location string) error {
			browser <- location
			return nil
		}, io.Discard)
	}()

	var location string
	select {
	case location = <-browser:
	case err := <-result:
		t.Fatalf("workbench launch failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("workbench launch timed out")
	}
	opened, err := url.Parse(location)
	if err != nil || opened.Hostname() != "127.0.0.1" {
		t.Fatalf("unexpected browser location: %q", location)
	}
	parameters, err := url.ParseQuery(opened.Fragment)
	if err != nil || parameters.Get("bootstrap") == "" {
		t.Fatal("workbench was opened without its bootstrap credential")
	}
	origin := opened.Scheme + "://" + opened.Host
	payload, err := json.Marshal(map[string]string{"bootstrap": parameters.Get("bootstrap")})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, origin+"/api/local/session", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", origin)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bootstrap request returned %d", resp.StatusCode)
	}
	client.CloseIdleConnections()
	resp, err = client.Get(origin + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("workbench stopped after browser disconnect: %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("workbench shutdown timed out")
	}
}

func TestGuestDownloadAndIsolation(t *testing.T) {
	contents := bytes.Repeat([]byte("shareport disk-file fixture\n"), 128)
	filePath := filepath.Join(t.TempDir(), "样例.txt")
	if err := os.WriteFile(filePath, contents, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := openShareFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	const host = "192.168.50.2:4176"
	handler := visitorHandler(host, "test-link", netip.MustParsePrefix("192.168.50.0/24"), file)
	tests := []struct {
		name       string
		path       string
		remote     string
		rangeValue string
		want       int
	}{
		{"management route", "/api/local/status", "192.168.50.42:52140", "", 404},
		{"invalid token", "/s/invalid/download", "192.168.50.42:52140", "", 404},
		{"different subnet", "/s/test-link/download", "192.168.51.42:52140", "", 403},
		{"landing page", "/s/test-link", "192.168.50.42:52140", "", 200},
		{"download", "/s/test-link/download", "192.168.50.42:52140", "", 200},
		{"range", "/s/test-link/download", "192.168.50.42:52140", "bytes=3-11", 206},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+host+test.path, nil)
			req.RemoteAddr = test.remote
			req.Header.Set("Range", test.rangeValue)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != test.want {
				t.Fatalf("status %d, want %d", res.Code, test.want)
			}
			switch test.name {
			case "landing page":
				if !strings.Contains(res.Body.String(), "样例.txt") || strings.Contains(res.Body.String(), filePath) {
					t.Fatalf("unexpected guest page %q", res.Body.String())
				}
			case "download":
				if sha256.Sum256(res.Body.Bytes()) != sha256.Sum256(contents) {
					t.Fatal("download differs from the selected disk file")
				}
				if !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") {
					t.Fatal("download did not set attachment disposition")
				}
			case "range":
				if !bytes.Equal(res.Body.Bytes(), contents[3:12]) {
					t.Fatal("Range response returned the wrong bytes")
				}
			}
		})
	}
}

func TestUnavailableInterfaceStopsVisitorListener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "check.txt")
	if err := os.WriteFile(path, []byte("verified file"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := openShareFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	unavailable := false
	publisher := newPublisher(Options{InterfaceIndex: 19}, file, func(context.Context, int, string) (network, error) {
		if unavailable {
			return network{}, errors.New("interface disconnected")
		}
		return network{netip.MustParseAddr("127.0.0.1"), netip.MustParsePrefix("127.0.0.0/8")}, nil
	})
	defer publisher.stop()
	publisher.refresh(context.Background())
	status := publisher.status()
	if status.State != "ready" || status.ShareURL == "" {
		t.Fatalf("not ready: %+v", status)
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get(status.ShareURL + "/download")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || string(data) != "verified file" {
		t.Fatalf("unexpected download: %s, %d, %v", data, res.StatusCode, err)
	}
	unavailable = true
	publisher.refresh(context.Background())
	if paused := publisher.status(); paused.State != "paused" || paused.ShareURL != "" {
		t.Fatalf("not paused: %+v", paused)
	}
	res, err = client.Get(status.ShareURL)
	if err == nil {
		res.Body.Close()
		t.Fatal("visitor listener stayed open")
	}
}

func TestNetworkSelection(t *testing.T) {
	tests := []struct {
		addresses []string
		requested string
		want      string
	}{
		{nil, "", ""},
		{[]string{"169.254.1.2/16"}, "", ""},
		{[]string{"192.168.1.4/24"}, "", "192.168.1.4"},
		{[]string{"192.168.1.4/24"}, "192.168.1.5", ""},
		{[]string{"192.168.1.4/24", "192.168.1.5/24"}, "", ""},
		{[]string{"192.168.1.4/24", "192.168.1.5/24"}, "192.168.1.5", "192.168.1.5"},
		{[]string{"10.30.1.4/24"}, "", "10.30.1.4"},
	}
	for _, test := range tests {
		got, err := chooseNetwork(test.addresses, test.requested)
		if test.want == "" {
			if err == nil {
				t.Fatalf("unexpected network selection: %v", got)
			}
		} else if err != nil || got.address.String() != test.want || got.subnet != got.subnet.Masked() {
			t.Fatalf("selection %+v, error %v, want %s", got, err, test.want)
		}
	}
}

func testAssets() fstest.MapFS {
	return fstest.MapFS{"index.html": {Data: []byte("<title>SharePort</title>")}}
}
