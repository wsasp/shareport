package publish

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fosPickFolders      = 0x20
	fosForceFileSystem  = 0x40
	fosAllowMultiSelect = 0x200
)

var (
	ole32              = windows.NewLazySystemDLL("ole32.dll")
	coInitializeEx     = ole32.NewProc("CoInitializeEx")
	coUninitialize     = ole32.NewProc("CoUninitialize")
	coCreateInstance   = ole32.NewProc("CoCreateInstance")
	coTaskMemFree      = ole32.NewProc("CoTaskMemFree")
	clsidFileOpen      = windows.GUID{Data1: 0xdc1c5a9c, Data2: 0xe88a, Data3: 0x4dde, Data4: [8]byte{0xa5, 0xa1, 0x60, 0xf8, 0x2a, 0x20, 0xae, 0xf7}}
	iidIFileOpenDialog = windows.GUID{Data1: 0xd57c7288, Data2: 0xd4ad, Data3: 0x4768, Data4: [8]byte{0xbe, 0x02, 0x9d, 0x96, 0x95, 0x32, 0xd9, 0x60}}
)

// The vtables include the inherited slots so the calls match the Windows SDK ABI.
type fileOpenDialog struct {
	vt *struct {
		queryInterface, addRef, release, show, setFileTypes, setFileTypeIndex, getFileTypeIndex uintptr
		advise, unadvise, setOptions, getOptions, setDefaultFolder, setFolder, getFolder        uintptr
		getCurrentSelection, setFileName, getFileName, setTitle, setOkButtonLabel               uintptr
		setFileNameLabel, getResult, addPlace, setDefaultExtension, close, setClientGUID        uintptr
		clearClientData, setFilter, getResults, getSelectedItems                                uintptr
	}
}

type shellItemArray struct {
	vt *struct {
		queryInterface, addRef, release, bindToHandler, getPropertyStore, getPropertyDescriptionList uintptr
		getAttributes, getCount, getItemAt, enumItems                                                uintptr
	}
}

type shellItem struct {
	vt *struct {
		queryInterface, addRef, release, bindToHandler, getParent, getDisplayName, getAttributes, compare uintptr
	}
}

func chooseNativePaths(name string, folder, multiple bool) ([]string, error) {
	var flags uint32
	if folder {
		flags |= fosPickFolders
	}
	if multiple {
		flags |= fosAllowMultiSelect
	}
	const (
		apartmentThreaded = 0x2
		inprocServer      = 0x1
		canceled          = 0x800704c7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)
	)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := coInitializeEx.Call(0, apartmentThreaded)
	if err := comError("CoInitializeEx", hr); err != nil {
		return nil, err
	}
	defer coUninitialize.Call()

	var dialog *fileOpenDialog
	hr, _, _ = coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidFileOpen)), 0, inprocServer,
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)), uintptr(unsafe.Pointer(&dialog)))
	if err := comError("CoCreateInstance", hr); err != nil {
		return nil, err
	}
	defer syscall.SyscallN(dialog.vt.release, uintptr(unsafe.Pointer(dialog)))

	var options uint32
	hr, _, _ = syscall.SyscallN(dialog.vt.getOptions, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&options)))
	if err := comError("IFileDialog.GetOptions", hr); err != nil {
		return nil, err
	}
	options |= fosForceFileSystem | flags
	hr, _, _ = syscall.SyscallN(dialog.vt.setOptions, uintptr(unsafe.Pointer(dialog)), uintptr(options))
	if err := comError("IFileDialog.SetOptions", hr); err != nil {
		return nil, err
	}
	title, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	hr, _, _ = syscall.SyscallN(dialog.vt.setTitle, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(title)))
	if err := comError("IFileDialog.SetTitle", hr); err != nil {
		return nil, err
	}
	hr, _, _ = syscall.SyscallN(dialog.vt.show, uintptr(unsafe.Pointer(dialog)), 0)
	if uint32(hr) == canceled {
		return []string{}, nil
	}
	if err := comError("IFileDialog.Show", hr); err != nil {
		return nil, err
	}
	if flags&fosAllowMultiSelect == 0 {
		var item *shellItem
		hr, _, _ = syscall.SyscallN(dialog.vt.getResult, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&item)))
		if err := comError("IFileDialog.GetResult", hr); err != nil {
			return nil, err
		}
		defer syscall.SyscallN(item.vt.release, uintptr(unsafe.Pointer(item)))
		path, err := item.filePath()
		if err != nil {
			return nil, err
		}
		return []string{path}, nil
	}

	var items *shellItemArray
	hr, _, _ = syscall.SyscallN(dialog.vt.getResults, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&items)))
	if err := comError("IFileOpenDialog.GetResults", hr); err != nil {
		return nil, err
	}
	defer syscall.SyscallN(items.vt.release, uintptr(unsafe.Pointer(items)))
	var count uint32
	hr, _, _ = syscall.SyscallN(items.vt.getCount, uintptr(unsafe.Pointer(items)), uintptr(unsafe.Pointer(&count)))
	if err := comError("IShellItemArray.GetCount", hr); err != nil {
		return nil, err
	}
	paths := make([]string, 0, count)
	for i := range count {
		path, err := items.filePath(i)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func (items *shellItemArray) filePath(index uint32) (string, error) {
	var item *shellItem
	hr, _, _ := syscall.SyscallN(items.vt.getItemAt, uintptr(unsafe.Pointer(items)), uintptr(index), uintptr(unsafe.Pointer(&item)))
	if err := comError("IShellItemArray.GetItemAt", hr); err != nil {
		return "", err
	}
	defer syscall.SyscallN(item.vt.release, uintptr(unsafe.Pointer(item)))
	return item.filePath()
}

func (item *shellItem) filePath() (string, error) {
	const sigdnFileSysPath = 0x80058000
	var path *uint16
	hr, _, _ := syscall.SyscallN(item.vt.getDisplayName, uintptr(unsafe.Pointer(item)), sigdnFileSysPath, uintptr(unsafe.Pointer(&path)))
	if err := comError("IShellItem.GetDisplayName", hr); err != nil {
		return "", err
	}
	defer coTaskMemFree.Call(uintptr(unsafe.Pointer(path)))
	return windows.UTF16PtrToString(path), nil
}

func comError(operation string, hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("%s: HRESULT 0x%08x", operation, uint32(hr))
	}
	return nil
}
