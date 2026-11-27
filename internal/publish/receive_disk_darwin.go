package publish

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

func validUploadLeaf(name string, limit int) bool {
	return goodName(name) && utf8.ValidString(name) && len(norm.NFD.String(name)) <= limit &&
		strings.TrimSpace(name) == name && !strings.ContainsRune(name, ':') && strings.IndexFunc(name, unicode.IsControl) == -1 && !stagePath(name)
}

func translateDisk(err error) error {
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return errReceiveDisk
	}
	return errReceiveTarget
}

func diskFree(path string) (uint64, error) {
	var filesystem unix.Statfs_t
	if err := unix.Statfs(path, &filesystem); err != nil {
		return 0, err
	}
	return filesystem.Bavail * uint64(filesystem.Bsize), nil
}

func moveUploadFile(target, stage *os.Root, u upload, name string) error {
	source, err := stage.Open(".")
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err := target.Open(".")
	if err != nil {
		return err
	}
	defer destination.Close()
	sourceFD, destinationFD := int(source.Fd()), int(destination.Fd())
	if id, err := stampAt(sourceFD, u.ID); err != nil || id.key != u.dataKey {
		return errSource
	}
	return unix.RenameatxNp(sourceFD, u.ID, destinationFD, name, unix.RENAME_EXCL)
}

func stampAt(parent int, name string) (fileStamp, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fileStamp{}, err
	}
	var dir unix.Stat_t
	if err := unix.Fstat(parent, &dir); err != nil || dir.Dev != stat.Dev {
		return fileStamp{}, errSource
	}
	return statStamp(parent, &stat)
}

func receiptChanged() error {
	return &receiveError{409, "此路径下的文件已变更，请在访达中核对。"}
}

func deleteReceiptFile(item receipt) error {
	if !validUploadLeaf(item.Name, 255) || !validToken(item.ID) || item.targetKey == "" || item.fileKey == "" {
		return errSource
	}
	root, _, err := verifiedRoot(item.Target, item.targetKey)
	if err != nil {
		return err
	}
	defer root.Close()
	parent, err := root.Open(".")
	if err != nil {
		return errSource
	}
	defer parent.Close()
	fd := int(parent.Fd())
	// The deterministic name also lets a later request recover an interrupted
	// delete. The folder is reserved and excluded from directory publication.
	stageName := stagePrefix + "delete-" + item.ID
	if err := unix.Mkdirat(fd, stageName, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
		return errReceiptDelete
	}
	stage, err := unix.Openat(fd, stageName, readFlags|unix.O_DIRECTORY, 0)
	if err != nil {
		return errReceiptDelete
	}
	defer unix.Close(stage)
	var info unix.Stat_t
	if err := unix.Fstat(stage, &info); err != nil || int(info.Uid) != os.Getuid() || info.Mode&0077 != 0 {
		return errReceiptDelete
	}
	defer func() {
		var current unix.Stat_t
		if unix.Fstatat(fd, stageName, &current, unix.AT_SYMLINK_NOFOLLOW) == nil && current.Ino == info.Ino && current.Dev == info.Dev {
			_ = unix.Unlinkat(fd, stageName, unix.AT_REMOVEDIR) // Retains any unresolved file.
		}
	}()
	const stagedName = "file"
	var staged unix.Stat_t
	err = unix.Fstatat(stage, stagedName, &staged, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		source, err := stampAt(fd, item.Name)
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		if err != nil || source.key != item.fileKey {
			return receiptChanged()
		}
		if err := unix.RenameatxNp(fd, item.Name, stage, stagedName, unix.RENAME_EXCL); err != nil {
			return errReceiptDelete
		}
		err = unix.Fstatat(stage, stagedName, &staged, unix.AT_SYMLINK_NOFOLLOW)
	} else if err != nil {
		return errReceiptDelete
	}
	if err != nil {
		return errReceiptDelete
	}
	id, stampErr := statStamp(stage, &staged)
	if stampErr != nil || staged.Mode&unix.S_IFMT != unix.S_IFREG || staged.Dev != info.Dev || id.key != item.fileKey {
		if err := unix.RenameatxNp(stage, stagedName, fd, item.Name, unix.RENAME_EXCL); err == nil {
			return receiptChanged()
		}
		path := filepath.Join(item.Target, stageName, stagedName)
		return &receiveError{409, fmt.Sprintf("收件文件已变更。为避免覆盖，移入的文件保存在 %s。", path)}
	}
	if err := unix.Unlinkat(stage, stagedName, 0); err != nil {
		return errReceiptDelete
	}
	return nil
}
