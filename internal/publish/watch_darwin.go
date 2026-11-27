package publish

import "shareportlite/internal/macos"

type treeWatch struct {
	path, key string
	stream    *macos.Watch
}

func watchTree(path, key string, notify func()) (*treeWatch, error) {
	root, _, err := verifiedRoot(path, key)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	stream, err := macos.WatchTree(path, notify)
	if err != nil {
		return nil, err
	}
	return &treeWatch{path: path, key: key, stream: stream}, nil
}

func (w *treeWatch) close() { w.stream.Close() }

func (w *treeWatch) matches(n node) bool {
	return w.stream.Active() && w.path == n.Anchor && w.key == n.RootKey
}
