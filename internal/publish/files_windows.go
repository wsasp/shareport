package publish

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func platformTokens() TokenProtection {
	return TokenProtection{
		protect: func(token []byte) ([]byte, error) { return dpapi(token, true) },
		recover: func(token []byte) ([]byte, error) { return dpapi(token, false) },
	}
}

func dpapi(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errInvalid
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data))))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

func fixedDrive(path string) bool {
	if len(path) != 3 || path[1:] != ":\\" {
		return false
	}
	name, err := windows.UTF16PtrFromString(path)
	return err == nil && windows.GetDriveType(name) == windows.DRIVE_FIXED
}

func diskPath(raw string) (string, error) {
	if !filepath.IsAbs(raw) || len(raw) < 3 || raw[2] != '\\' || !fixedDrive(raw[:3]) ||
		strings.ContainsAny(raw[2:], ":/") {
		return "", errInvalid
	}
	path := filepath.Clean(raw)
	for _, part := range strings.Split(path[3:], "\\") {
		if part != "" && !filepath.IsLocal(part) {
			return "", errInvalid
		}
		if strings.TrimRight(part, " .") != part {
			return "", errInvalid
		}
	}
	return path, nil
}

func isWithin(base, path string) bool {
	base = strings.TrimRight(base, "\\")
	return strings.EqualFold(path, base) || strings.EqualFold(strings.TrimRight(path, "\\"), base) ||
		strings.HasPrefix(strings.ToLower(path), strings.ToLower(base)+"\\")
}

func noReparse(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		data, ok := info.Sys().(*syscall.Win32FileAttributeData)
		if !ok || data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return errSource
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

func stamp(file *os.File) (fileStamp, error) {
	return handleStamp(windows.Handle(file.Fd()))
}

func handleStamp(handle windows.Handle) (fileStamp, error) {
	var id struct {
		Volume uint64
		ID     [16]byte
	}
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo, (*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id))); err != nil {
		return fileStamp{}, err
	}
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes                          uint32
		_                                   uint32
	}
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return fileStamp{}, err
	}
	if basic.Attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fileStamp{}, errSource
	}
	return fileStamp{key: fmt.Sprintf("%016x:%x:%x", id.Volume, id.ID, basic.Created), change: basic.Changed}, nil
}

func exactFile(root *os.Root, base, relative string) (*os.File, os.FileInfo, fileStamp, error) {
	target := filepath.Join(base, relative)
	if !filepath.IsLocal(relative) || noReparse(target) != nil {
		return nil, nil, fileStamp{}, errSource
	}
	file, err := root.Open(relative)
	if err != nil {
		return nil, nil, fileStamp{}, errSource
	}
	info, infoErr := file.Stat()
	id, idErr := stamp(file)
	finalPath, pathErr := handlePath(file)
	if infoErr != nil || idErr != nil || pathErr != nil || !strings.EqualFold(finalPath, target) ||
		noReparse(target) != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
		file.Close()
		return nil, nil, fileStamp{}, errSource
	}
	return file, info, id, nil
}

func handlePath(file *os.File) (string, error) {
	buffer := make([]uint16, 512)
	handle := windows.Handle(file.Fd())
	n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
	if err == nil && n >= uint32(len(buffer)) && n < 32768 {
		buffer = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
	}
	if err != nil || n >= uint32(len(buffer)) {
		return "", errSource
	}
	return filepath.Clean(strings.TrimPrefix(windows.UTF16ToString(buffer[:n]), "\\\\?\\")), nil
}

func verifiedRoot(base, key string) (*os.Root, string, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, "", errSource
	}
	handle, info, id, err := exactFile(root, base, ".")
	if err != nil {
		root.Close()
		return nil, "", err
	}
	handle.Close()
	if !info.IsDir() || (key != "" && key != id.key) {
		root.Close()
		return nil, "", errSource
	}
	return root, id.key, nil
}

func mappingPathKey(*os.Root) (func(string) string, error) { return strings.ToLower, nil }
