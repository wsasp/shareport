package publish

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

type receiveClient struct {
	f        fixture
	token    string
	receiver string
	owner    string
	cookie   *http.Cookie
}

func newReceiverFixture(t *testing.T, f fixture, target, password string) receiveClient {
	t.Helper()
	output := f.owner("POST", "/receivers", map[string]any{"name": "收件回归", "target": target, "password": password, "start": true}, 201)
	item := decode[receiver](t, output)
	return attachReceiver(t, f, item.ID, strings.Repeat("1", 64), password)
}

func attachReceiver(t *testing.T, f fixture, id, owner, password string) receiveClient {
	t.Helper()
	item, err := f.p.store.receiver(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	token, err := f.p.store.tokens.recover(item.token)
	if err != nil {
		t.Fatal(err)
	}
	c := receiveClient{f: f, token: string(token), receiver: id, owner: owner}
	response := f.request(f.guest, "POST", c.api()+"/session", map[string]string{"password": password}, 204, nil, nil)
	c.cookie = response.Result().Cookies()[0]
	return c
}

func (c receiveClient) api() string { return "/api/receive/" + c.token }
func (c receiveClient) tus() string { return "/tus/" + c.token + "/uploads" }

func (c receiveClient) request(method, path string, data []byte, status int, extras map[string]string) *httptest.ResponseRecorder {
	c.f.t.Helper()
	req := httptest.NewRequest(method, testHost+path, bytes.NewReader(data))
	req.Header.Set("Origin", testHost)
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("X-Receive-Key", c.owner)
	req.AddCookie(c.cookie)
	for key, value := range extras {
		req.Header.Set(key, value)
	}
	resp := httptest.NewRecorder()
	c.f.guest.ServeHTTP(resp, req)
	if resp.Code != status {
		c.f.t.Fatalf("%s %s got %d want %d: %s", method, path, resp.Code, status, resp.Body.String())
	}
	return resp
}

func (c receiveClient) create(name, request string, contents []byte, expected int) string {
	c.f.t.Helper()
	return c.createSized(name, request, fmt.Sprintf("%x", sha256.Sum256(contents)), int64(len(contents)), expected)
}

func (c receiveClient) createSized(name, request, digest string, size int64, expected int) string {
	c.f.t.Helper()
	encode := func(value string) string { return base64.StdEncoding.EncodeToString([]byte(value)) }
	response := c.request("POST", c.tus(), nil, expected, map[string]string{
		"Upload-Length": strconv.FormatInt(size, 10), "X-Upload-Request-ID": request,
		"Upload-Metadata": "filename " + encode(name) + ",sha256 " + encode(digest),
	})
	return response.Header().Get("Location")
}

func (c receiveClient) patch(path string, data []byte, offset int, expected int) {
	c.f.t.Helper()
	c.request("PATCH", path, data, expected, map[string]string{"Upload-Offset": strconv.Itoa(offset), "Content-Type": "application/offset+octet-stream"})
}

func (c receiveClient) complete(path string) {
	c.f.t.Helper()
	id := filepath.Base(path)
	c.request("POST", c.api()+"/uploads/"+id+"/commit", nil, 202, nil)
	c.f.p.reconcileReceives(c.f.t.Context())
	c.request("POST", c.api()+"/uploads/"+id+"/commit", nil, 200, nil)
}

func TestReceiveResumeNoOverwriteAndPublish(t *testing.T) {
	f := newFixture(t)
	writeSource(t, filepath.Join(f.source, "会议.pdf"), []byte("original"))
	c := newReceiverFixture(t, f, f.source, "验证密码")
	const request = "0123456789abcdef0123456789abcdef"
	body := bytes.Repeat([]byte("0123456789ABCDEF"), 1<<20)
	path := c.create("会议.pdf", request, body, 201)
	if second := c.create("会议.pdf", request, body, 201); second != path {
		t.Fatal("duplicate creation changed Location")
	}
	c.create("另一个文件.pdf", request, body, 409)
	c.patch(path, body[:receiveChunk], 0, 204)
	other := attachReceiver(t, f, c.receiver, strings.Repeat("2", 64), "验证密码")
	other.request("HEAD", path, nil, 404, nil)
	if list := decode[[]uploadView](t, other.request("GET", other.api()+"/uploads", nil, 200, nil)); len(list) != 0 {
		t.Fatal("foreign browser received private state")
	}

	reopened := makeFixture(t, testService(t, f.dir), f.dir, f.source)
	Before := c
	Before.f = reopened
	Before.request("HEAD", path, nil, 401, nil)
	c = attachReceiver(t, reopened, c.receiver, c.owner, "验证密码")
	head := c.request("HEAD", path, nil, 200, nil)
	if offset := head.Header().Get("Upload-Offset"); offset != "4194304" {
		t.Fatalf("restored offset %s", offset)
	}
	c.patch(path, body[:receiveChunk], 0, 409)
	for offset := int(receiveChunk); offset < len(body); offset += int(receiveChunk) {
		c.patch(path, body[offset:offset+int(receiveChunk)], offset, 204)
	}
	c.complete(path)
	if data, err := os.ReadFile(filepath.Join(f.source, "会议.pdf")); err != nil || string(data) != "original" {
		t.Fatal("original was replaced")
	}
	if data, err := os.ReadFile(filepath.Join(f.source, "会议 (2).pdf")); err != nil || sha256.Sum256(data) != sha256.Sum256(body) {
		t.Fatal("saved digest differs")
	}
	recordPath := "/receivers/" + c.receiver + "/receipts"
	records := decode[[]receipt](t, reopened.owner("GET", recordPath, nil, 200))
	if len(records) != 1 || records[0].Name != "会议 (2).pdf" {
		t.Fatalf("unexpected records %+v", records)
	}
	spacePath := reopened.add("发布")
	reopened.owner("POST", recordPath+"/"+records[0].ID+"/publish", map[string]string{"space": filepath.Base(spacePath)}, 201)
	reopened.owner("POST", recordPath+"/"+records[0].ID+"/publish", map[string]string{"space": filepath.Base(spacePath)}, 204)
	reopened.owner("POST", spacePath+"/start", nil, 204)
	link := reopened.link(spacePath)
	reopened.owner("DELETE", "/receivers/"+c.receiver, nil, 204)
	reopened.request(reopened.guest, "GET", link+"/nodes", nil, 200, nil, nil)
}

func TestReceiveCommitJournalRecovery(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			f := newFixture(t)
			c := newReceiverFixture(t, f, f.source, "")
			body := []byte("resume finalize")
			url := c.create("资料.txt", "0123456789abcdef0123456789abcdef", body, 201)
			c.patch(url, body, 0, 204)
			id := filepath.Base(url)
			u, err := f.p.store.upload(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.p.store.db.ExecContext(t.Context(), "UPDATE receive_uploads SET phase='moving',candidate=? WHERE id=?", u.name, u.ID); err != nil {
				t.Fatal(err)
			}
			if moved {
				target, stage, err := u.roots()
				if err != nil {
					t.Fatal(err)
				}
				err = moveUploadFile(target, stage, u, u.name)
				target.Close()
				stage.Close()
				if err != nil {
					t.Fatal(err)
				}
			} else {
				writeSource(t, filepath.Join(f.source, u.name), []byte("occupied during crash"))
			}
			restarted := makeFixture(t, testService(t, f.dir), f.dir, f.source)
			restarted.p.reconcileReceives(t.Context())
			restarted.p.reconcileReceives(t.Context())
			c = attachReceiver(t, restarted, c.receiver, c.owner, "")
			replay := decode[uploadView](t, c.request("POST", c.api()+"/uploads/"+id+"/commit", nil, 200, nil))
			name := u.name
			if !moved {
				name = "资料 (2).txt"
			}
			if replay.SavedName != name {
				t.Fatalf("committed %q, want %q", replay.SavedName, name)
			}
			if data, err := os.ReadFile(filepath.Join(f.source, name)); err != nil || !bytes.Equal(data, body) {
				t.Fatalf("unexpected recovered bytes: %q %v", data, err)
			}
			if _, err := os.Stat(u.stage()); !os.IsNotExist(err) {
				t.Fatalf("staging was not cleaned: %v", err)
			}
		})
	}
}

func TestDeleteReceivedFileChecksIdentityAndRemovesRecord(t *testing.T) {
	f := newFixture(t)
	const name = "待删除.txt"
	c := newReceiverFixture(t, f, f.source, "")
	data := []byte("received file")
	location := c.create(name, strings.Repeat("a", 32), data, 201)
	c.patch(location, data, 0, 204)
	c.complete(location)
	id := filepath.Base(location)
	records := "/receivers/" + c.receiver + "/receipts"
	record := records + "/" + id
	other := newReceiverFixture(t, f, f.source, "")
	f.owner("DELETE", "/receivers/"+other.receiver+"/receipts/"+id, nil, 404)
	f.request(f.guest, "DELETE", "/api/local"+record, nil, 404, nil, nil)

	space := f.add("收件发布")
	ref := decode[node](t, f.owner("POST", record+"/publish", map[string]string{"space": filepath.Base(space)}, 201))
	f.owner("POST", space+"/start", nil, 204)
	// Reopen with the prior nodes schema to exercise existing receipt references.
	if _, err := f.p.store.db.Exec("ALTER TABLE nodes DROP COLUMN file_key; PRAGMA user_version=2"); err != nil {
		t.Fatal(err)
	}
	f = makeFixture(t, testService(t, f.dir), f.dir, f.source)
	download := f.link(space) + "/nodes/" + ref.ID + "/download"
	f.request(f.guest, "GET", download, nil, 200, nil, nil)
	path := filepath.Join(f.source, name)
	moved := filepath.Join(f.source, "改名后的原件.txt")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	writeSource(t, path, []byte("different file"))
	f.owner("DELETE", record, nil, 409)
	if contents, err := os.ReadFile(path); err != nil || string(contents) != "different file" {
		t.Fatalf("replacement changed: %q, %v", contents, err)
	}
	items := decode[[]receipt](t, f.owner("GET", records, nil, 200))
	if len(items) != 1 || items[0].ID != id {
		t.Fatalf("deletion failure changed receipt: %+v", items)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, path); err != nil {
		t.Fatal(err)
	}
	f.owner("DELETE", record, nil, 204)
	f.owner("DELETE", record, nil, 404)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("received file still present: %v", err)
	}
	c = attachReceiver(t, f, c.receiver, c.owner, "")
	c.request("POST", c.api()+"/uploads/"+id+"/commit", nil, 200, nil)
	items = decode[[]receipt](t, f.owner("GET", records, nil, 200))
	if len(items) != 0 {
		t.Fatalf("unexpected receipt after deletion: %+v", items)
	}
	f.request(f.guest, "GET", download, nil, 503, nil, nil)
	writeSource(t, path, []byte("new file with the old name"))
	f.request(f.guest, "GET", download, nil, 503, nil, nil)

	// A record left by a prior file-only deletion can be removed too.
	const missing = "原件已删除.txt"
	location = c.create(missing, strings.Repeat("b", 32), data, 201)
	c.patch(location, data, 0, 204)
	c.complete(location)
	if err := os.Remove(filepath.Join(f.source, missing)); err != nil {
		t.Fatal(err)
	}
	f.owner("DELETE", records+"/"+filepath.Base(location), nil, 204)
	if items := decode[[]receipt](t, f.owner("GET", records, nil, 200)); len(items) != 0 {
		t.Fatalf("missing file's receipt was retained: %+v", items)
	}
}

func TestReceiveFileSizeLimit(t *testing.T) {
	f := newFixture(t)
	c := newReceiverFixture(t, f, f.source, "")
	const maxSize int64 = 20 << 30
	f.p.receive.freeSpace = func(string) (uint64, error) { return uint64(maxSize + receiveReserve), nil }
	length := strconv.FormatInt(maxSize, 10)
	options := c.request(http.MethodOptions, c.tus(), nil, 204, nil)
	if size := options.Header().Get("Tus-Max-Size"); size != length {
		t.Fatalf("Tus-Max-Size = %q, want %s", size, length)
	}
	request, digest := strings.Repeat("a", 32), strings.Repeat("0", 64)
	c.createSized("超限.bin", request, digest, maxSize+1, 413)
	path := c.createSized("上限.bin", request, digest, maxSize, 201)
	c.patch(path, []byte{1}, 0, 204)
	head := c.request(http.MethodHead, path, nil, 200, nil)
	if head.Header().Get("Upload-Length") != length || head.Header().Get("Upload-Offset") != "1" {
		t.Fatalf("unexpected upload progress headers: %v", head.Header())
	}
}

func TestReceiveRevocationTargetsAndLimits(t *testing.T) {
	f := newFixture(t)
	c := newReceiverFixture(t, f, f.source, "")
	const request = "0123456789abcdef0123456789abcdef"
	c.create("CON.txt", request, []byte("bad"), 400)
	path := c.create("保留.txt", request, []byte("body"), 201)
	u, err := f.p.store.upload(t.Context(), filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	newTarget := t.TempDir()
	taskPath := "/receivers/" + c.receiver
	f.owner("PATCH", taskPath, map[string]string{"name": "换目录", "target": newTarget}, 204)
	spacePath := f.add("避免目录重叠")
	f.owner("POST", spacePath+"/nodes", map[string]string{"kind": "mount", "source": f.source}, 409)
	c.patch(path, []byte("body"), 0, 204)
	c.complete(path)
	if _, err := os.Stat(filepath.Join(f.source, "保留.txt")); err != nil {
		t.Fatal(err)
	}
	f.owner("POST", spacePath+"/nodes", map[string]string{"kind": "mount", "source": f.source}, 201)
	f.owner("PATCH", taskPath, map[string]string{"name": "不能改回去", "target": f.source}, 409)
	expired := c.create("过期.txt", strings.Repeat("d", 32), []byte("expiring"), 201)
	if _, err := f.p.store.db.ExecContext(t.Context(), "UPDATE receive_uploads SET touched=? WHERE id=?", time.Now().Add(-receiveTTL-time.Minute).UnixMilli(), filepath.Base(expired)); err != nil {
		t.Fatal(err)
	}
	c.request("HEAD", expired, nil, 410, nil)
	f.p.reconcileReceives(t.Context())
	unstarted := strings.Repeat("c", 32)
	c.request("DELETE", c.api()+"/requests/"+unstarted, nil, 204, nil)
	c.create("取消.txt", unstarted, []byte("late POST"), 410)
	active := c.create("撤销.txt", strings.Repeat("b", 32), []byte("revoke"), 201)
	f.owner("POST", taskPath+"/stop", nil, 204)
	c.request("HEAD", active, nil, 410, nil)
	f.p.reconcileReceives(t.Context())
	f.owner("POST", taskPath+"/start", nil, 204)
	newClient := attachReceiver(t, f, c.receiver, c.owner, "")
	newClient.request("HEAD", active, nil, 410, nil)
	files, err := os.ReadDir(newTarget)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, item := range files {
		names = append(names, item.Name())
	}
	sort.Strings(names)
	if len(names) != 0 {
		t.Fatalf("stale temporary entries: %v (old upload %s)", names, u.ID)
	}
}

func TestReceiveMigrationFromPublishedDatabase(t *testing.T) {
	dir, source := t.TempDir(), t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, "shareport.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(schema); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("A", 26)
	hash := sha256.Sum256([]byte(token))
	encrypted, err := testTokens().protect([]byte(token))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("INSERT INTO spaces(id,name,running,token_hash,token_secret) VALUES('stage-two','已发布',1,?,?)", hash[:], encrypted); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("INSERT INTO nodes(id,space,name,name_key,kind) VALUES('folder','stage-two','子目录','子目录','folder')"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	f := makeFixture(t, testService(t, dir), dir, source)
	f.request(f.guest, "GET", "/api/share/"+token, nil, 200, nil, nil)
	view := decode[listing](t, f.owner("GET", "/spaces/stage-two/nodes", nil, 200))
	if len(view.Items) != 1 || view.Items[0].Name != "子目录" {
		t.Fatalf("stage two nodes changed: %+v", view)
	}
	var version int
	if err := f.p.store.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatalf("database version %d: %v", version, err)
	}
	newReceiverFixture(t, f, source, "")
}

func TestReceiveConcurrentNamesAndStorageErrors(t *testing.T) {
	f := newFixture(t)
	c := newReceiverFixture(t, f, f.source, "")
	alternate := attachReceiver(t, f, c.receiver, strings.Repeat("3", 64), "")
	writeSource(t, filepath.Join(f.source, "同名.txt"), []byte("existing"))
	first, second := []byte("first"), []byte("second")
	firstPath := c.create("同名.txt", strings.Repeat("a", 32), first, 201)
	secondPath := alternate.create("同名.txt", strings.Repeat("b", 32), second, 201)
	t.Run("simultaneous writes", func(t *testing.T) {
		for _, entry := range []struct {
			client receiveClient
			path   string
			body   []byte
		}{
			{c, firstPath, first}, {alternate, secondPath, second},
		} {
			t.Run(entry.path, func(t *testing.T) {
				t.Parallel()
				entry.client.f.t = t
				entry.client.patch(entry.path, entry.body, 0, 204)
				entry.client.request("POST", entry.client.api()+"/uploads/"+filepath.Base(entry.path)+"/commit", nil, 202, nil)
			})
		}
	})
	f.p.reconcileReceives(t.Context())
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(f.source, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if read("同名.txt") != "existing" {
		t.Fatal("existing file was replaced")
	}
	files := []string{read("同名 (2).txt"), read("同名 (3).txt")}
	sort.Strings(files)
	if files[0] != "first" || files[1] != "second" {
		t.Fatal(files)
	}
	f.p.receive.freeSpace = func(string) (uint64, error) { return uint64(receiveReserve) - 1, nil }
	c.create("磁盘不足.txt", strings.Repeat("c", 32), first, 507)
	f.p.receive.freeSpace = diskFree
	damaged := c.createSized("摘要错误.txt", strings.Repeat("d", 32), strings.Repeat("0", 64), int64(len(first)), 201)
	c.patch(damaged, first, 0, 204)
	id := filepath.Base(damaged)
	c.request("POST", c.api()+"/uploads/"+id+"/commit", nil, 202, nil)
	f.p.reconcileReceives(t.Context())
	status := decode[uploadView](t, c.request("GET", c.api()+"/uploads/"+id, nil, 200, nil))
	if status.State != "failed" {
		t.Fatalf("bad digest state %s", status.State)
	}
	if _, err := os.Stat(filepath.Join(f.source, "摘要错误.txt")); !os.IsNotExist(err) {
		t.Fatal("damaged upload was saved")
	}
}

func TestReceivePasswordAndLinkRevocationRemainScoped(t *testing.T) {
	f := newFixture(t)
	one := newReceiverFixture(t, f, f.source, "旧密码")
	two := newReceiverFixture(t, f, f.source, "另一密码")
	path := one.create("旧.txt", strings.Repeat("a", 32), []byte("first receiver"), 201)
	otherPath := two.create("另.txt", strings.Repeat("a", 32), []byte("second receiver"), 201)
	task := "/receivers/" + one.receiver
	f.owner("PATCH", task, map[string]any{"name": "已改密", "target": f.source, "password": "新密码"}, 204)
	one.request("HEAD", path, nil, 401, nil)
	one = attachReceiver(t, f, one.receiver, one.owner, "新密码")
	one.request("HEAD", path, nil, 410, nil)
	path = one.create("将撤销.txt", strings.Repeat("b", 32), []byte("rotation"), 201)
	f.owner("POST", task+"/reset-link", nil, 204)
	one.request("HEAD", path, nil, 404, nil)
	two.request("HEAD", otherPath, nil, 200, nil)
}
