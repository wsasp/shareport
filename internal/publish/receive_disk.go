package publish

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tus/tusd/v2/pkg/filestore"
	tusd "github.com/tus/tusd/v2/pkg/handler"
)

const stagePrefix = ".shareport-lite-upload-"

var errReceiptDelete = &receiveError{409, "无法删除收件文件。请检查文件权限，或关闭正在使用它的程序。"}

func (u upload) stage() string { return filepath.Join(u.target, stagePrefix+u.ID) }

func (u upload) roots() (*os.Root, *os.Root, error) {
	if u.stageKey == "" || !validToken(u.ID) {
		return nil, nil, errReceiveTarget
	}
	target, _, err := verifiedRoot(u.target, u.targetKey)
	if err != nil {
		return nil, nil, errReceiveTarget
	}
	stage, _, err := verifiedRoot(u.stage(), u.stageKey)
	if err != nil {
		target.Close()
		return nil, nil, errReceiveTarget
	}
	return target, stage, nil
}

func (u upload) data(stage *os.Root) (*os.File, os.FileInfo, fileStamp, error) {
	file, info, id, err := exactFile(stage, u.stage(), u.ID)
	if err != nil {
		return nil, nil, fileStamp{}, err
	}
	if !info.Mode().IsRegular() || (u.dataKey != "" && id.key != u.dataKey) {
		file.Close()
		return nil, nil, fileStamp{}, errReceiveTarget
	}
	return file, info, id, nil
}

func (p *Service) initStage(ctx context.Context, u *upload) error {
	target, _, err := verifiedRoot(u.target, u.targetKey)
	if err != nil {
		return errReceiveTarget
	}
	defer target.Close()
	if u.stageKey == "" {
		name := filepath.Base(u.stage())
		if err := target.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return translateDisk(err)
		}
		root, key, err := verifiedRoot(u.stage(), "")
		if err != nil {
			return errReceiveTarget
		}
		dir, err := root.Open(".")
		if err != nil {
			root.Close()
			return errReceiveTarget
		}
		entries, err := dir.ReadDir(1)
		dir.Close()
		root.Close()
		if len(entries) != 0 || (err != nil && !errors.Is(err, io.EOF)) {
			return errReceiveTarget
		}
		_, err = p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET stage_key=? WHERE id=?", key, u.ID)
		if err != nil {
			return err
		}
		u.stageKey = key
	}
	stage, _, err := verifiedRoot(u.stage(), u.stageKey)
	if err != nil {
		return errReceiveTarget
	}
	defer stage.Close()
	store := filestore.New(u.stage())
	binary, binaryErr := stage.Lstat(u.ID)
	info, infoErr := stage.Lstat(u.ID + ".info")
	if binaryErr == nil && !binary.Mode().IsRegular() || infoErr == nil && !info.Mode().IsRegular() {
		return errReceiveTarget
	}
	if binaryErr != nil && !errors.Is(binaryErr, os.ErrNotExist) || infoErr != nil && !errors.Is(infoErr, os.ErrNotExist) {
		return errReceiveTarget
	}
	if binaryErr != nil || infoErr != nil {
		// No transfer is authorized in the creating state. A half-created
		// sidecar can safely be recreated when the POST is retried.
		if binaryErr == nil && binary.Size() != 0 {
			return errReceiveTarget
		}
		if _, err := store.NewUpload(ctx, tusd.FileInfo{ID: u.ID, Size: u.size}); err != nil {
			return translateDisk(err)
		}
	} else {
		existing, err := store.GetUpload(ctx, u.ID)
		if err != nil {
			return errReceiveTarget
		}
		state, err := existing.GetInfo(ctx)
		if err != nil || state.Size != u.size || state.Offset != 0 || state.Storage[filestore.StorageKeyPath] != filepath.Join(u.stage(), u.ID) {
			return errReceiveTarget
		}
	}
	file, _, id, err := u.data(stage)
	if err != nil {
		return errReceiveTarget
	}
	file.Close()
	_, err = p.store.db.ExecContext(ctx, "UPDATE receive_uploads SET data_key=?,phase='receiving' WHERE id=? AND phase='creating'", id.key, u.ID)
	return err
}

func stagePath(path string) bool {
	for _, name := range strings.Split(strings.ToLower(path), string(filepath.Separator)) {
		if strings.HasPrefix(name, stagePrefix) {
			return true
		}
	}
	return false
}

func safeUploadName(name string) bool {
	return validUploadLeaf(name, 240)
}

func numberedName(name string, n int) string {
	if n == 1 {
		return name
	}
	ext := filepath.Ext(name)
	if ext == name {
		ext = ""
	}
	return strings.TrimSuffix(name, ext) + fmt.Sprintf(" (%d)", n) + ext
}
