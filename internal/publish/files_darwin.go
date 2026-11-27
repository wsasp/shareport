package publish

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"shareportlite/internal/macos"
)

func diskPath(raw string) (string, error) {
	if !filepath.IsAbs(raw) || strings.ContainsRune(raw, 0) {
		return "", errInvalid
	}
	return filepath.Clean(raw), nil
}

func isWithin(base, path string) bool {
	anchor, err := os.Stat(base)
	if err != nil {
		return base == path
	}
	for current := path; ; current = filepath.Dir(current) {
		if info, err := os.Stat(current); err == nil && os.SameFile(anchor, info) {
			return true
		}
		if current == filepath.Dir(current) {
			return false
		}
	}
}

func regularOrDirectory(stat *unix.Stat_t) bool {
	kind := stat.Mode & unix.S_IFMT
	return kind == unix.S_IFREG || kind == unix.S_IFDIR
}

func statStamp(fd int, stat *unix.Stat_t) (fileStamp, error) {
	if !regularOrDirectory(stat) {
		return fileStamp{}, errSource
	}
	volume, err := macos.VolumeID(fd)
	if err != nil {
		return fileStamp{}, err
	}
	// The APFS volume UUID stays stable if the device number changes on remount.
	key := fmt.Sprintf("apfs:%x:%x:%x:%x", volume, stat.Ino, stat.Btim.Sec, stat.Btim.Nsec)
	return fileStamp{key: key, change: stat.Ctim.Nano()}, nil
}

func stamp(file *os.File) (fileStamp, error) {
	fd := int(file.Fd())
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return fileStamp{}, err
	}
	return statStamp(fd, &stat)
}

const readFlags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

func openRelative(parent *os.File, path string) (*os.File, error) {
	if !filepath.IsLocal(path) {
		return nil, errSource
	}
	current := parent
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for index, name := range parts {
		flags := readFlags
		if index < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		// Reject device nodes and pipes before opening the leaf. O_NOFOLLOW and
		// the descriptor checks below also cover replacements after this check.
		var stat unix.Stat_t
		fd := int(current.Fd())
		err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil && !regularOrDirectory(&stat) {
			err = errSource
		}
		var childFD int
		if err == nil {
			childFD, err = unix.Openat(fd, name, flags, 0)
		}
		if current != parent {
			current.Close()
		}
		if err != nil {
			return nil, err
		}
		current = os.NewFile(uintptr(childFD), name)
		var actual unix.Stat_t
		err = unix.Fstat(childFD, &actual)
		if err != nil || actual.Dev != stat.Dev || actual.Ino != stat.Ino || actual.Btim != stat.Btim || !regularOrDirectory(&actual) {
			current.Close()
			return nil, errSource
		}
	}
	return current, nil
}

func openAbsolute(path string) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, errSource
	}
	systemRoot, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	defer systemRoot.Close()
	// /var, /tmp and /etc are system-provided aliases on macOS. Resolve only
	// those aliases; user-provided links in the rest of the path stay blocked.
	path = filepath.Clean(path)
	first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch first {
	case "var", "tmp", "etc":
		path = "/private" + path
	}
	return openRelative(systemRoot, filepath.Join(".", strings.TrimPrefix(path, "/")))
}

func localAPFS(file *os.File) bool {
	var filesystem unix.Statfs_t
	return unix.Fstatfs(int(file.Fd()), &filesystem) == nil && filesystem.Flags&unix.MNT_LOCAL != 0 &&
		unix.ByteSliceToString(filesystem.Fstypename[:]) == "apfs"
}

func verifiedRoot(base, key string) (*os.Root, string, error) {
	checked, err := openAbsolute(base)
	if err != nil {
		return nil, "", errSource
	}
	defer checked.Close()
	expected, err := stamp(checked)
	if err != nil || key != "" && key != expected.key || !localAPFS(checked) {
		return nil, "", errSource
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, "", errSource
	}
	current, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, "", errSource
	}
	actual, err := stamp(current)
	current.Close()
	if err != nil || actual.key != expected.key {
		root.Close()
		return nil, "", errSource
	}
	return root, actual.key, nil
}

func exactFile(root *os.Root, _ string, relative string) (*os.File, os.FileInfo, fileStamp, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, nil, fileStamp{}, errSource
	}
	defer dir.Close()
	file, err := openRelative(dir, relative)
	if err != nil {
		return nil, nil, fileStamp{}, errSource
	}
	info, infoErr := file.Stat()
	identity, idErr := stamp(file)
	var parent, child unix.Stat_t
	parentErr := unix.Fstat(int(dir.Fd()), &parent)
	childErr := unix.Fstat(int(file.Fd()), &child)
	if infoErr != nil || idErr != nil || parentErr != nil || childErr != nil || parent.Dev != child.Dev {
		file.Close()
		return nil, nil, fileStamp{}, errSource
	}
	return file, info, identity, nil
}

func noReparse(path string) error {
	file, err := openAbsolute(path)
	if err == nil {
		file.Close()
	}
	return err
}

func mappingPathKey(root *os.Root) (func(string) string, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	const pcCaseSensitive = 11 // _PC_CASE_SENSITIVE in Darwin's sys/unistd.h.
	sensitive, err := unix.Fpathconf(int(dir.Fd()), pcCaseSensitive)
	if err != nil || sensitive < 0 {
		return nil, errSource
	}
	if sensitive != 0 {
		return norm.NFD.String, nil
	}
	fold := cases.Fold()
	return func(path string) string { return norm.NFD.String(fold.String(path)) }, nil
}
