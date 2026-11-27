package publish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

type mapping struct {
	rootKey  string
	byID     map[string]node
	children map[string][]node
	partial  bool
}

type indexes struct {
	mu   sync.RWMutex
	data map[string]*mapping
	wake chan struct{}
}

func (i *indexes) get(mount node) *mapping {
	i.mu.RLock()
	defer i.mu.RUnlock()
	current := i.data[mount.ID]
	if current == nil || current.rootKey != mount.RootKey {
		return nil
	}
	return current
}

func (i *indexes) find(id string) (node, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	for _, current := range i.data {
		if item, ok := current.byID[id]; ok {
			return item, true
		}
	}
	return node{}, false
}

func (i *indexes) notify() {
	select {
	case i.wake <- struct{}{}:
	default:
	}
}

func (p *Service) Monitor(ctx context.Context) {
	watcher, err := fsnotify.NewBufferedWatcher(1024)
	trees := map[string]*treeWatch{}
	defer func() {
		for _, tree := range trees {
			tree.close()
		}
	}()
	var events <-chan fsnotify.Event
	var watcherErrors <-chan error
	if err == nil {
		defer watcher.Close()
		events, watcherErrors = watcher.Events, watcher.Errors
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	p.cleanDroppedFiles(ctx)
	for {
		p.reconcile(ctx, watcher, trees)
		select {
		case <-ctx.Done():
			return
		case <-p.index.wake:
		case <-tick.C:
			p.cleanDroppedFiles(ctx)
		case _, ok := <-events:
			if !ok {
				events = nil
			}
		case _, ok := <-watcherErrors:
			if !ok {
				watcherErrors = nil
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	drain:
		for remaining := 512; remaining > 0; remaining-- {
			select {
			case <-p.index.wake:
			case _, ok := <-events:
				if !ok {
					events = nil
				}
			case _, ok := <-watcherErrors:
				if !ok {
					watcherErrors = nil
				}
			default:
				break drain
			}
			if ctx.Err() != nil {
				return
			}
		}
	}
}

func (p *Service) reconcile(ctx context.Context, watcher *fsnotify.Watcher, trees map[string]*treeWatch) {
	mounts, err := p.store.queryNodes(ctx, "WHERE kind='mount'")
	if err != nil {
		return
	}
	sort.SliceStable(mounts, func(i, j int) bool { return len(mounts[i].Anchor) < len(mounts[j].Anchor) })
	result := map[string]*mapping{}
	activeTrees := map[string]bool{}
	watched := map[string]bool{}
	if watcher != nil {
		for _, path := range watcher.WatchList() {
			watched[path] = false
		}
	}
	watch := func(path string) {
		if watcher == nil {
			return
		}
		if _, exists := watched[path]; exists || watcher.Add(path) == nil {
			watched[path] = true
		}
	}
	for _, mount := range mounts {
		if ctx.Err() != nil {
			return
		}
		covered := false
		for id := range activeTrees {
			if tree := trees[id]; tree != nil && isWithin(tree.path, mount.Anchor) {
				covered = true
				break
			}
		}
		if !covered {
			watch(filepath.Dir(mount.Anchor))
		}
		tree := trees[mount.ID]
		if tree != nil && (covered || !tree.matches(mount)) {
			tree.close()
			delete(trees, mount.ID)
			tree = nil
		}
		if tree == nil && !covered {
			tree, _ = watchTree(mount.Anchor, mount.RootKey, p.index.notify)
			if tree != nil {
				trees[mount.ID] = tree
			}
		}
		if current := p.scanMount(ctx, mount); current != nil && p.store.carryRules(ctx, mount, current.byID) == nil {
			result[mount.ID] = current
			activeTrees[mount.ID] = true
		}
	}
	if ctx.Err() != nil {
		return
	}
	if watcher != nil {
		for path, keep := range watched {
			if !keep {
				_ = watcher.Remove(path)
			}
		}
	}
	for id, tree := range trees {
		if !activeTrees[id] {
			tree.close()
			delete(trees, id)
		}
	}
	p.index.mu.Lock()
	p.index.data = result
	p.index.mu.Unlock()
}

func (p *Service) scanMount(ctx context.Context, mount node) *mapping {
	root, _, err := verifiedRoot(mount.Anchor, mount.RootKey)
	if err != nil {
		return nil
	}
	defer root.Close()
	pathKey, err := mappingPathKey(root)
	if err != nil {
		return nil
	}
	index := &mapping{rootKey: mount.RootKey, byID: map[string]node{}, children: map[string][]node{}}
	type pending struct{ relative, parent string }
	queue := []pending{{".", mount.ID}}
	for len(queue) != 0 && ctx.Err() == nil {
		dir := queue[0]
		queue = queue[1:]
		handle, _, _, err := exactFile(root, mount.Anchor, dir.relative)
		if err != nil {
			index.partial = true
			continue
		}
		entries, err := handle.ReadDir(-1)
		handle.Close()
		if err != nil {
			index.partial = true
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return nil
			}
			relative := filepath.Join(dir.relative, entry.Name())
			if isWithin(p.dir, filepath.Join(mount.Anchor, relative)) || stagePath(relative) || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			f, info, stamp, err := exactFile(root, mount.Anchor, relative)
			if err != nil {
				index.partial = true
				continue
			}
			f.Close()
			key := pathKey(relative)
			sum := sha256.Sum256([]byte(mount.ID + "\x00" + key + "\x00" + stamp.key))
			item := node{ID: "m-" + hex.EncodeToString(sum[:]), Parent: dir.parent, Space: mount.Space, Name: entry.Name(),
				Kind: "file", Anchor: mount.Anchor, RootKey: mount.RootKey, mount: mount.ID, relative: relative, pathKey: key, fileKey: stamp.key, Permissions: allPermissions}
			if info.IsDir() {
				item.Kind = "mapped-folder"
				queue = append(queue, pending{relative, item.ID})
			} else {
				describe(&item, info)
			}
			index.byID[item.ID] = item
			index.children[item.Parent] = append(index.children[item.Parent], item)
		}
		sort.Slice(index.children[dir.parent], func(a, b int) bool {
			return strings.ToLower(index.children[dir.parent][a].Name) < strings.ToLower(index.children[dir.parent][b].Name)
		})
	}
	return index
}

func describe(item *node, info os.FileInfo) {
	item.Size = info.Size()
	item.Modified = info.ModTime().UnixMilli()
	item.Format = previewFormat(info.Name())
}
