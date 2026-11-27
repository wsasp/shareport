package publish

import (
	"errors"
	"os"
	"path/filepath"
)

var errSource = errors.New("源文件或目录不可用，请重新定位。")

type fileStamp struct {
	key    string
	change int64
}

func (p *Service) selectSource(n *node, path string) error {
	path, err := diskPath(path)
	if err != nil || isWithin(p.dir, path) || stagePath(path) {
		return errInvalid
	}
	base, relative := path, "."
	if n.Kind == "file" {
		base, relative = filepath.Dir(path), filepath.Base(path)
	}
	root, key, err := verifiedRoot(base, "")
	if err != nil {
		return err
	}
	defer root.Close()
	f, info, id, err := exactFile(root, base, relative)
	if err != nil {
		return err
	}
	f.Close()
	if (n.Kind == "mount") != info.IsDir() {
		return errInvalid
	}
	if n.Source != path || (n.fileKey != "" && n.fileKey != id.key) {
		n.ReceiptID, n.fileKey = "", ""
	}
	n.Source, n.Anchor, n.RootKey = path, base, key
	return nil
}

func (p *Service) openNode(n node) (*os.File, os.FileInfo, fileStamp, error) {
	root, _, err := verifiedRoot(n.Anchor, n.RootKey)
	if err != nil {
		return nil, nil, fileStamp{}, err
	}
	defer root.Close()
	relative := filepath.Base(n.Source)
	if n.mount != "" {
		relative = n.relative
	}
	if isWithin(p.dir, filepath.Join(n.Anchor, relative)) && !p.isDropped(n) {
		return nil, nil, fileStamp{}, errSource
	}
	f, info, id, err := exactFile(root, n.Anchor, relative)
	if err != nil {
		return nil, nil, fileStamp{}, err
	}
	if ((n.mount != "" || n.fileKey != "") && n.fileKey != id.key) || ((n.Kind == "file") != info.Mode().IsRegular()) {
		f.Close()
		return nil, nil, fileStamp{}, errSource
	}
	return f, info, id, nil
}
