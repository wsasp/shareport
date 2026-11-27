package publish

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const dropStorage = "dropped-files"

func (p *Service) dropAnchor(id string) string {
	return filepath.Join(p.dir, dropStorage, id)
}

func (p *Service) isDropped(n node) bool {
	return n.Kind == "file" && n.mount == "" && validToken(n.ID) &&
		strings.EqualFold(n.Anchor, p.dropAnchor(n.ID)) &&
		strings.EqualFold(filepath.Dir(n.Source), n.Anchor) && safeUploadName(filepath.Base(n.Source))
}

func (p *Service) dropRoot(create bool) (*os.Root, error) {
	dir, _, err := verifiedRoot(p.dir, "")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if create {
		if err := dir.Mkdir(dropStorage, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	root, _, err := verifiedRoot(filepath.Join(p.dir, dropStorage), "")
	return root, err
}

func (p *Service) importDroppedFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name, parent := r.URL.Query().Get("name"), r.URL.Query().Get("parent")
	if !safeUploadName(name) {
		problem(w, 400, "文件名不适合保存，请重命名后再拖入。")
		return
	}
	tooLargeMessage := fmt.Sprintf("单个拖入文件不能超过 %d GiB。", maxUploadFileGiB)
	if r.ContentLength > maxUploadFileBytes {
		problem(w, 413, tooLargeMessage)
		return
	}
	n := node{
		ID: rand.Text(), Space: r.PathValue("space"), Parent: parent, Name: name,
		Kind: "file", Permissions: allPermissions, Dropped: true,
	}
	if _, err := p.store.getSpace(ctx, n.Space); err != nil {
		failed(w, err)
		return
	}
	if parent != "" {
		item, err := p.store.getNode(ctx, n.Space, parent)
		if err != nil || item.Kind != "folder" {
			problem(w, 400, "请把文件拖入空间根目录或虚拟子目录。")
			return
		}
	}

	if !p.dropMu.TryLock() {
		problem(w, 429, "正在导入其他文件，请稍后重试。")
		return
	}
	defer p.dropMu.Unlock()
	base, err := p.dropRoot(true)
	if err != nil {
		problem(w, 507, "无法创建本机副本，请检查磁盘空间和目录权限。")
		return
	}
	defer base.Close()
	if err := base.Mkdir(n.ID, 0700); err != nil {
		problem(w, 507, "无法创建本机副本，请检查磁盘空间和目录权限。")
		return
	}

	n.Anchor = p.dropAnchor(n.ID)
	n.Source = filepath.Join(n.Anchor, name)
	folder, key, err := verifiedRoot(n.Anchor, "")
	if err != nil {
		_ = base.Remove(n.ID)
		failed(w, err)
		return
	}
	n.RootKey = key
	stored := false
	defer func() {
		if !stored {
			_ = folder.Remove(name)
		}
		_ = folder.Close()
		if !stored {
			_ = base.Remove(n.ID)
		}
	}()

	file, err := folder.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		problem(w, 507, "无法保存本机副本，请检查磁盘空间和目录权限。")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadFileBytes)
	size, err := io.Copy(file, cancelableRead{ctx: ctx, source: r.Body})
	if err == nil && r.ContentLength >= 0 && size != r.ContentLength {
		_ = file.Close()
		problem(w, 400, "文件未完整导入，请重新拖入。")
		return
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			problem(w, 413, tooLargeMessage)
		case ctx.Err() == nil:
			problem(w, 507, "保存本机副本失败，请检查磁盘空间后重试。")
		}
		return
	}

	p.mutation.Lock()
	defer p.mutation.Unlock()
	if _, err := p.store.getSpace(ctx, n.Space); err != nil {
		failed(w, err)
		return
	}
	siblings, err := p.store.queryNodes(ctx, "WHERE space=? AND COALESCE(parent,'')=?", n.Space, parent)
	if err != nil {
		failed(w, err)
		return
	}
	used := make(map[string]bool, len(siblings))
	for _, item := range siblings {
		used[strings.ToLower(item.Name)] = true
	}
	for i := 2; used[strings.ToLower(n.Name)]; i++ {
		n.Name = numberedName(name, i)
	}
	if err := p.store.saveNode(ctx, n, true); err != nil {
		failed(w, err)
		return
	}
	stored = true
	n.Size, n.Format = size, previewFormat(name)
	respond(w, 201, n)
}

// Reclaims copies left by removed references or an interrupted import. Each
// directory is reserved for one generated ID and at most one regular file.
func (p *Service) cleanDroppedFiles(ctx context.Context) {
	if !p.dropMu.TryLock() {
		return
	}
	defer p.dropMu.Unlock()
	base, err := p.dropRoot(false)
	if err != nil {
		return
	}
	defer base.Close()
	dir, err := base.Open(".")
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return
	}
	for _, entry := range entries {
		id := entry.Name()
		if ctx.Err() != nil {
			return
		}
		if !entry.IsDir() || !validToken(id) {
			continue
		}
		var exists bool
		err := p.store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM nodes WHERE id=? AND anchor=?)", id, p.dropAnchor(id)).Scan(&exists)
		if err != nil || exists {
			continue
		}
		if removeDroppedContents(p.dropAnchor(id)) {
			_ = base.Remove(id)
		}
	}
}

func removeDroppedContents(path string) bool {
	root, _, err := verifiedRoot(path, "")
	if err != nil {
		return false
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	entries, err := dir.ReadDir(2)
	_ = dir.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	if len(entries) == 0 {
		return true
	}
	if len(entries) != 1 || !entries[0].Type().IsRegular() || !safeUploadName(entries[0].Name()) ||
		noReparse(filepath.Join(path, entries[0].Name())) != nil {
		return false
	}
	return root.Remove(entries[0].Name()) == nil
}
