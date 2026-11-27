package publish

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func deleteReceiptFile(item receipt) error {
	if !validUploadLeaf(item.Name, 255) || item.targetKey == "" || item.fileKey == "" {
		return errSource
	}
	root, _, err := verifiedRoot(item.Target, item.targetKey)
	if err != nil {
		return err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return errSource
	}
	defer directory.Close()
	name, err := windows.NewNTUnicodeString(item.Name)
	if err != nil {
		return errSource
	}

	// Open relative to the verified directory and delete through the same handle
	// that proves the file's identity, even when another process changes the path.
	attrs := windows.OBJECT_ATTRIBUTES{
		RootDirectory: windows.Handle(directory.Fd()), ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE,
	}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var file windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&file, windows.DELETE|windows.FILE_READ_ATTRIBUTES, &attrs, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	switch err {
	case windows.STATUS_OBJECT_NAME_NOT_FOUND, windows.STATUS_NO_SUCH_FILE, windows.STATUS_DELETE_PENDING:
		return nil
	case nil:
		defer windows.CloseHandle(file)
	default:
		return errReceiptDelete
	}
	identity, err := handleStamp(file)
	if err != nil || identity.key != item.fileKey {
		return &receiveError{409, "此路径下的文件已变更，请在资源管理器中核对。"}
	}
	deleteFile := byte(1) // FILE_DISPOSITION_INFO.DeleteFile
	if err := windows.SetFileInformationByHandle(file, windows.FileDispositionInfo, &deleteFile, 1); err != nil {
		return errReceiptDelete
	}
	return nil
}

func validUploadLeaf(name string, maxUnits int) bool {
	if !goodName(name) || !filepath.IsLocal(name) || strings.TrimSpace(name) != name ||
		strings.HasSuffix(name, ".") || strings.ContainsAny(name, "<>:\"|?*") || stagePath(name) ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 || len(utf16.Encode([]rune(name))) > maxUnits {
		return false
	}
	// Also reject DOS devices with whitespace before the extension.
	base, _, _ := strings.Cut(name, ".")
	return filepath.IsLocal(strings.TrimSpace(base)) || base == ""
}

func translateDisk(err error) error {
	if errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL) {
		return errReceiveDisk
	}
	return errReceiveTarget
}

func diskFree(path string) (uint64, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var free uint64
	err = windows.GetDiskFreeSpaceEx(name, &free, nil, nil)
	return free, err
}

func moveUploadFile(_, _ *os.Root, u upload, name string) error {
	from, to := filepathForData(u), filepath.Join(u.target, name)
	source, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(source, target, windows.MOVEFILE_WRITE_THROUGH)
}
