package publish

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDroppedFileSizeLimit(t *testing.T) {
	f := newFixture(t)
	space := f.add("验证拖入文件大小")
	path := testHost + "/api/local" + space + "/nodes/import?name=large.bin"
	const maxSize int64 = 20 << 30
	for _, tc := range []struct {
		size    int64
		code    int
		message string
	}{
		{maxSize, 400, "文件未完整导入"},
		{maxSize + 1, 413, "20 GiB"},
	} {
		// A short body lets the test exercise the declared size without writing 20 GiB.
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("partial"))
		req.ContentLength = tc.size
		res := httptest.NewRecorder()
		f.local.ServeHTTP(res, req)
		if res.Code != tc.code || !strings.Contains(res.Body.String(), tc.message) {
			t.Fatalf("size %d: got %d %s, want %d containing %q", tc.size, res.Code, res.Body, tc.code, tc.message)
		}
	}
}

func TestDroppedFilesPersistAndRespectPublicationPermissions(t *testing.T) {
	f := newFixture(t)
	spacePath := f.add("发布拖入文件")
	folder := f.addNode(spacePath, "folder", "当前目录", "", "")
	original := writeSource(t, filepath.Join(f.source, "说明.txt"), []byte("origin"))
	f.addNode(spacePath, "file", "", original, folder.ID)
	dest := "/api/local" + spacePath + "/nodes/import?" + url.Values{"name": {"说明.txt"}, "parent": {folder.ID}}.Encode()
	drop := func(handler http.Handler, path, data string, code int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", testHost+path, strings.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != code {
			t.Fatalf("drop status %d, expected %d: %s", res.Code, code, res.Body)
		}
		return res
	}
	drop(f.guest, dest, "guest writes are forbidden", 404)
	copied := decode[node](t, drop(f.local, dest, "dropped content", 201))
	duplicate := decode[node](t, drop(f.local, dest, "second copy", 201))
	if copied.Name != "说明 (2).txt" || duplicate.Name != "说明 (3).txt" ||
		!copied.Dropped || copied.Parent != folder.ID {
		t.Fatalf("unexpected imports: %+v and %+v", copied, duplicate)
	}
	if contents, err := os.ReadFile(original); err != nil || string(contents) != "origin" {
		t.Fatalf("original file changed: %q %v", contents, err)
	}
	f.owner("POST", spacePath+"/nodes", map[string]string{"kind": "file", "source": copied.Source}, 400)
	f.owner("POST", spacePath+"/start", nil, 204)
	link := f.link(spacePath)
	reopened := makeFixture(t, testService(t, f.dir), f.dir, f.source)
	reopened.p.cleanDroppedFiles(t.Context())
	view := decode[listing](t, reopened.owner("GET", spacePath+"/nodes?parent="+folder.ID, nil, 200))
	if len(view.Items) != 3 || !view.Items[0].Dropped || !view.Items[1].Dropped {
		t.Fatalf("unexpected saved entries %+v", view.Items)
	}
	endpoint := link + "/nodes/" + copied.ID + "/download"
	packet := reopened.request(reopened.guest, "GET", endpoint, nil, 200, nil, nil)
	if packet.Body.String() != "dropped content" {
		t.Fatalf("received %q", packet.Body.String())
	}
	reopened.owner("PATCH", spacePath+"/nodes/"+copied.ID, map[string]int{"permissions": visible | preview}, 204)
	reopened.request(reopened.guest, "GET", endpoint, nil, 403, nil, nil)
	reopened.owner("DELETE", spacePath+"/nodes/"+folder.ID, nil, 204)
	reopened.p.cleanDroppedFiles(t.Context())
	for _, file := range []node{copied, duplicate} {
		if _, err := os.Stat(file.Source); !os.IsNotExist(err) {
			t.Fatalf("copy was retained after removing its folder: %v", err)
		}
	}
	if _, err := os.Stat(original); err != nil {
		t.Fatal(err)
	}
}
