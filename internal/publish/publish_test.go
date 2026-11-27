package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const testHost = "http://192.168.1.2:4176"

type fixture struct {
	t            *testing.T
	p            *Service
	local, guest http.Handler
	dir, source  string
}

func testTokens() TokenProtection {
	if runtime.GOOS == "windows" {
		return platformTokens()
	}
	return EncryptedTokens(func(bool) ([32]byte, error) {
		return sha256.Sum256([]byte("isolated publish tests")), nil
	})
}

func testService(t *testing.T, dir string) *Service {
	t.Helper()
	p, err := OpenWithTokenProtection(dir, Network{Address: func() string { return testHost }}, testTokens())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir, source := t.TempDir(), t.TempDir()
	return makeFixture(t, testService(t, dir), dir, source)
}

func makeFixture(t *testing.T, p *Service, dir, source string) fixture {
	t.Helper()
	local := http.NewServeMux()
	p.RegisterLocal(local)
	guest, err := p.Visitor(fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{t, p, local, guest, dir, source}
}

func (f fixture) request(handler http.Handler, method, path string, body any, want int, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, testHost+path, bytes.NewReader(encoded))
	req.Header.Set("Origin", testHost)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != want {
		f.t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, want, res.Body)
	}
	return res
}

func decode[T any](t *testing.T, res *httptest.ResponseRecorder) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func (f fixture) owner(method, route string, body any, code int) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.request(f.local, method, "/api/local"+route, body, code, nil, nil)
}

func (f fixture) add(name string) string {
	f.t.Helper()
	res := f.owner("POST", "/spaces", map[string]string{"name": name}, 201)
	return "/spaces/" + decode[space](f.t, res).ID
}

func (f fixture) addNode(spacePath, kind, name, source, parent string) node {
	f.t.Helper()
	input := map[string]string{"kind": kind, "parent": parent}
	if name != "" {
		input["name"] = name
	}
	if source != "" {
		input["source"] = source
	}
	return decode[node](f.t, f.owner("POST", spacePath+"/nodes", input, 201))
}

func (f fixture) link(spacePath string) string {
	f.t.Helper()
	for _, p := range decode[[]space](f.t, f.owner("GET", "/spaces", nil, 200)) {
		if strings.HasSuffix(spacePath, "/"+p.ID) && p.ShareURL != "" {
			return "/api/share/" + strings.TrimPrefix(p.ShareURL, testHost+"/s/")
		}
	}
	f.t.Fatal("active link missing")
	return ""
}

func writeSource(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSpacesPermissionsAndRecovery(t *testing.T) {
	f := newFixture(t)
	original := []byte("actual-file-on-disk")
	path := writeSource(t, filepath.Join(f.source, "会议资料.txt"), original)
	spacePath := f.add("资料")
	f.owner("POST", spacePath+"/start", nil, 400)
	outer := f.addNode(spacePath, "folder", "一级", "", "")
	inner := f.addNode(spacePath, "folder", "二级", "", outer.ID)
	file := f.addNode(spacePath, "file", "", path, "")
	f.owner("PATCH", spacePath+"/nodes/"+file.ID, map[string]string{"parent": inner.ID}, 204)
	f.owner("PATCH", spacePath+"/nodes/"+outer.ID, map[string]string{"parent": inner.ID}, 400)
	f.owner("POST", spacePath+"/password", map[string]string{"password": "测试密码"}, 204)
	f.owner("POST", spacePath+"/start", nil, 204)
	link := f.link(spacePath)
	f.request(f.guest, "GET", link+"/nodes", nil, 401, nil, nil)
	login := func(p fixture, target, password string, code int) *http.Cookie {
		res := p.request(p.guest, "POST", target+"/session", map[string]string{"password": password}, code, nil, nil)
		if code == 204 {
			return res.Result().Cookies()[0]
		}
		return nil
	}
	login(f, link, "wrong", 401)
	session := login(f, link, "测试密码", 204)
	directory := link + "/nodes?parent=" + inner.ID
	list := decode[listing](t, f.request(f.guest, "GET", directory, nil, 200, session, nil))
	if len(list.Trail) != 2 || len(list.Items) != 1 || list.Items[0].Name != "会议资料.txt" || list.Items[0].Source != "" {
		t.Fatalf("bad listing %+v", list)
	}
	fileURL := link + "/nodes/" + file.ID
	res := f.request(f.guest, "GET", fileURL+"/download", nil, 200, session, nil)
	if sha256.Sum256(res.Body.Bytes()) != sha256.Sum256(original) ||
		!strings.Contains(res.Header().Get("Content-Disposition"), "filename*=utf-8") {
		t.Fatal("download bytes or filename differ")
	}
	res = f.request(f.guest, "GET", fileURL+"/download", nil, 206, session, map[string]string{"Range": "bytes=0-5"})
	if res.Body.String() != string(original[:6]) {
		t.Fatal("wrong partial response")
	}
	f.owner("PATCH", spacePath+"/nodes/"+file.ID, map[string]int{"permissions": preview | download}, 204)
	res = f.request(f.guest, "GET", directory+"&q="+url.QueryEscape("会议"), nil, 200, session, nil)
	if len(decode[listing](t, res).Items) != 0 {
		t.Fatal("hidden file appeared in search")
	}
	f.request(f.guest, "HEAD", fileURL+"/download", nil, 404, session, nil)
	f.owner("PATCH", spacePath+"/nodes/"+file.ID, map[string]int{"permissions": visible | download}, 204)
	f.request(f.guest, "GET", fileURL+"/preview", nil, 403, session, nil)
	f.request(f.guest, "HEAD", fileURL+"/download", nil, 200, session, nil)

	other := f.add("另一个空间")
	f.addNode(other, "file", "", path, "")
	f.owner("POST", other+"/password", map[string]string{"password": "另一个密码"}, 204)
	f.owner("POST", other+"/start", nil, 204)
	otherLink := f.link(other)
	f.request(f.guest, "GET", otherLink, nil, 401, session, nil)
	otherSession := login(f, otherLink, "另一个密码", 204)

	f.owner("POST", spacePath+"/stop", nil, 204)
	f.request(f.guest, "GET", link, nil, 410, session, nil)
	f.owner("POST", spacePath+"/start", nil, 204)
	if f.link(spacePath) != link {
		t.Fatal("restart changed token")
	}
	f.request(f.guest, "GET", link, nil, 401, session, nil)
	session = login(f, link, "测试密码", 204)
	f.owner("POST", spacePath+"/password", map[string]string{"password": "更新密码"}, 204)
	f.request(f.guest, "GET", link, nil, 401, session, nil)
	session = login(f, link, "更新密码", 204)
	f.owner("POST", spacePath+"/reset-link", nil, 204)
	f.request(f.guest, "GET", link, nil, 404, session, nil)
	f.request(f.guest, "GET", otherLink, nil, 200, otherSession, nil)
	newLink := f.link(spacePath)
	if newLink == link {
		t.Fatal("rotation did not change token")
	}
	session = login(f, newLink, "更新密码", 204)

	reopened := makeFixture(t, testService(t, f.dir), f.dir, f.source)
	if reopened.link(spacePath) != newLink {
		t.Fatal("reopening did not restore token")
	}
	reopened.request(reopened.guest, "GET", newLink, nil, 401, session, nil)
	newCookie := login(reopened, newLink, "更新密码", 204)
	reopened.request(reopened.guest, "GET", newLink+"/nodes/"+file.ID+"/preview", nil, 403, newCookie, nil)
	reopened.owner("DELETE", spacePath+"/nodes/"+outer.ID, nil, 204)
	reopened.request(reopened.guest, "GET", newLink, nil, 410, newCookie, nil)
	reopened.owner("DELETE", spacePath, nil, 204)
	reopened.request(reopened.guest, "GET", newLink, nil, 404, newCookie, nil)
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, original) {
		t.Fatal("source changed after reference was removed")
	}
}

func TestPasswordVerificationRateLimit(t *testing.T) {
	f := newFixture(t)
	s := f.add("验证限速")
	path := writeSource(t, filepath.Join(f.source, "note.txt"), []byte("note"))
	f.addNode(s, "file", "", path, "")
	f.owner("POST", s+"/password", map[string]string{"password": "correct"}, 204)
	f.owner("POST", s+"/start", nil, 204)
	verification := f.link(s) + "/session"
	for range 5 {
		f.request(f.guest, "POST", verification, map[string]string{"password": "wrong"}, 401, nil, nil)
	}
	res := f.request(f.guest, "POST", verification, map[string]string{"password": "correct"}, 429, nil, nil)
	if res.Header().Get("Retry-After") == "" {
		t.Fatal("missing retry delay")
	}
}

func TestMappingPreservesPolicyAndTracksDisk(t *testing.T) {
	f := newFixture(t)
	root := filepath.Join(f.source, "mount")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := writeSource(t, filepath.Join(root, "secret.txt"), []byte("old"))
	writeSource(t, filepath.Join(root, "open.txt"), []byte("open"))
	s := f.add("映射")
	mount := f.addNode(s, "mount", "", root, "")
	f.owner("POST", s+"/start", nil, 204)
	link := f.link(s)
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { defer close(finished); f.p.Monitor(ctx) }()
	defer func() { cancel(); <-finished }()
	mapped := func(name string) node {
		t.Helper()
		for end := time.Now().Add(7 * time.Second); time.Now().Before(end); time.Sleep(75 * time.Millisecond) {
			req := httptest.NewRequest("GET", testHost+"/api/local"+s+"/nodes?parent="+mount.ID, nil)
			res := httptest.NewRecorder()
			f.local.ServeHTTP(res, req)
			if res.Code != 200 {
				continue
			}
			list := decode[listing](t, res)
			for _, item := range list.Items {
				if item.Name == name {
					return item
				}
			}
		}
		t.Fatalf("mapped item %s never appeared", name)
		return node{}
	}
	item := mapped("secret.txt")
	f.owner("PATCH", s+"/nodes/"+item.ID, map[string]int{"permissions": preview | download}, 204)
	f.request(f.guest, "GET", link+"/nodes/"+item.ID+"/download", nil, 404, nil, nil)
	sub := filepath.Join(root, "新目录")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, filepath.Join(root, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	writeSource(t, old, []byte("replacement"))
	renamed := mapped("renamed.txt")
	replacement := mapped("secret.txt")
	if renamed.Permissions&visible != 0 || replacement.Permissions&visible != 0 || replacement.ID == item.ID {
		t.Fatal("rename/replacement released hidden permissions")
	}
	if err := os.Rename(filepath.Join(root, "renamed.txt"), filepath.Join(sub, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	mappedSub := mapped("新目录")
	var moved bool
	for end := time.Now().Add(7 * time.Second); time.Now().Before(end); time.Sleep(75 * time.Millisecond) {
		res := f.owner("GET", s+"/nodes?parent="+mappedSub.ID, nil, 200)
		list := decode[listing](t, res)
		if len(list.Items) == 1 && list.Items[0].Name == "renamed.txt" {
			if list.Items[0].Permissions&visible != 0 {
				t.Fatal("move released permission")
			}
			moved = true
			break
		}
	}
	if !moved {
		t.Fatal("moved file not visible to owner")
	}
	if err := os.Rename(old, filepath.Join(sub, "replacement.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(sub, "renamed.txt"), filepath.Join(sub, "renamed-again.txt")); err != nil {
		t.Fatal(err)
	}
	writeSource(t, filepath.Join(sub, "renamed.txt"), []byte("second replacement"))
	for end := time.Now().Add(7 * time.Second); ; time.Sleep(75 * time.Millisecond) {
		list := decode[listing](t, f.owner("GET", s+"/nodes?parent="+mappedSub.ID, nil, 200))
		if len(list.Items) == 3 {
			for _, item := range list.Items {
				if item.Permissions&visible != 0 {
					t.Fatalf("%s lost its inherited restriction", item.Name)
				}
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("changes were not reconciled")
		}
	}
	renameOutsideScan(t, root, root+"-previous")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	writeSource(t, filepath.Join(root, "open.txt"), []byte("new root"))
	f.request(f.guest, "GET", link+"/nodes?parent="+mount.ID, nil, 503, nil, nil)
	if err := os.Remove(filepath.Join(root, "open.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	renameOutsideScan(t, root+"-previous", root)
	mapped("open.txt")
	f.owner("DELETE", s+"/nodes/"+mount.ID, nil, 204)
	if _, err := os.Stat(filepath.Join(sub, "replacement.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestPDFPageNavigation(t *testing.T) {
	f := newFixture(t)
	s := f.add("多页预览")
	pdf := new(strings.Builder)
	pdf.WriteString("%PDF-1.5\n")
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 2 /Kids [3 0 R 4 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Resources << >> /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Resources << >> /Contents 6 0 R >>",
	}
	for _, stream := range []string{"1 0 0 rg 0 0 72 72 re f\n", "0 0 1 rg 0 0 72 72 re f\n"} {
		objects = append(objects, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))
	}
	var offsets []int
	for i, object := range objects {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(pdf, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := pdf.Len()
	fmt.Fprintf(pdf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	file := f.addNode(s, "file", "", writeSource(t, filepath.Join(f.source, "多页.pdf"), []byte(pdf.String())), "")
	f.owner("POST", s+"/start", nil, 204)
	path := f.link(s) + "/nodes/" + file.ID + "/preview"
	meta := decode[struct{ Pages int }](t, f.request(f.guest, "GET", path, nil, 200, nil, nil))
	if meta.Pages != 2 {
		t.Fatalf("pages = %d", meta.Pages)
	}
	first := f.request(f.guest, "GET", path+"/1", nil, 200, nil, nil).Body.Bytes()
	second := f.request(f.guest, "GET", path+"/2", nil, 200, nil, nil).Body.Bytes()
	if bytes.Equal(first, second) {
		t.Fatal("PDF pages should render different contents")
	}
	f.request(f.guest, "GET", path+"/3", nil, 404, nil, nil)
}

func renameOutsideScan(t *testing.T, oldPath, newPath string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := os.Rename(oldPath, newPath)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
}

func TestDerivativesAndPreviewAuthorization(t *testing.T) {
	f := newFixture(t)
	s := f.add("预览")
	img := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	img.SetColorIndex(0, 0, 1)
	var pngBytes, jpegBytes, gifBytes bytes.Buffer
	for _, err := range []error{png.Encode(&pngBytes, img), jpeg.Encode(&jpegBytes, img, nil),
		gif.EncodeAll(&gifBytes, &gif.GIF{Image: []*image.Paletted{img, img}, Delay: []int{10, 20}, LoopCount: 0})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	webp, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := os.ReadFile(filepath.Join("..", "..", "testdata", "handoff.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		data   []byte
		output string
	}{
		{"image.png", pngBytes.Bytes(), "image/png"}, {"image.jpeg", jpegBytes.Bytes(), "image/png"},
		{"image.gif", gifBytes.Bytes(), "image/gif"}, {"image.webp", webp, "image/png"}, {"handoff.pdf", pdf, "image/png"},
		{"broken.pdf", []byte("%PDF- broken"), ""},
	} {
		path := writeSource(t, filepath.Join(f.source, test.name), append(append([]byte{}, test.data...), []byte("trailing-original-marker")...))
		item := f.addNode(s, "file", "", path, "")
		f.owner("PATCH", s+"/nodes/"+item.ID, map[string]int{"permissions": visible | preview}, 204)
		f.owner("POST", s+"/start", nil, 204)
		endpoint := f.link(s) + "/nodes/" + item.ID
		f.request(f.guest, "HEAD", endpoint+"/download", nil, 403, nil, map[string]string{"Range": "bytes=0-5"})
		if test.output == "" {
			f.request(f.guest, "GET", endpoint+"/preview", nil, 422, nil, nil)
			continue
		}
		f.request(f.guest, "GET", endpoint+"/preview", nil, 200, nil, nil)
		res := f.request(f.guest, "GET", endpoint+"/preview/1", nil, 200, nil, nil)
		if res.Header().Get("Content-Type") != test.output || bytes.Contains(res.Body.Bytes(), []byte("trailing-original-marker")) {
			t.Fatalf("%s sent the original content or an invalid type", test.name)
		}
		if img, _, err := image.Decode(res.Body); err != nil || img.Bounds().Empty() {
			t.Fatalf("%s preview not decodable: %v", test.name, err)
		}
		f.owner("PATCH", s+"/nodes/"+item.ID, map[string]int{"permissions": visible | download}, 204)
		f.request(f.guest, "GET", endpoint+"/preview/1", nil, 403, nil, nil)
	}
}
