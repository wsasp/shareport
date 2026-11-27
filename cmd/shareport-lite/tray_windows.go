package main

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico tray_windows.ico -o icon_windows_amd64.syso

//go:embed tray_windows.ico
var windowsTrayIcon []byte

const (
	trayClassName = "SharePortLite.Tray"
	trayIconID    = 1
	trayCallback  = 0x8000 + 1 // WM_APP + 1
	trayOpen      = 1
	trayQuit      = 2

	wmNull        = 0x0000
	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmContextMenu = 0x007b
	wmLeftUp      = 0x0202
	ninKeySelect  = 0x0401

	nimAdd        = 0
	nimDelete     = 2
	nimSetFocus   = 3
	nimSetVersion = 4
	nifMessage    = 0x01
	nifIcon       = 0x02
	nifTip        = 0x04
	nifShowTip    = 0x80

	wsExToolWindow = 0x80
	tpmRightButton = 0x02
	tpmNoNotify    = 0x80
	tpmReturnCmd   = 0x100
	smCXSmallIcon  = 49
)

var (
	trayUser32             = windows.NewLazySystemDLL("user32.dll")
	trayShell32            = windows.NewLazySystemDLL("shell32.dll")
	registerWindowClass    = trayUser32.NewProc("RegisterClassExW")
	registerWindowMessage  = trayUser32.NewProc("RegisterWindowMessageW")
	createWindow           = trayUser32.NewProc("CreateWindowExW")
	destroyWindow          = trayUser32.NewProc("DestroyWindow")
	defaultWindowProc      = trayUser32.NewProc("DefWindowProcW")
	getMessage             = trayUser32.NewProc("GetMessageW")
	translateMessage       = trayUser32.NewProc("TranslateMessage")
	dispatchMessage        = trayUser32.NewProc("DispatchMessageW")
	postMessage            = trayUser32.NewProc("PostMessageW")
	postQuitMessage        = trayUser32.NewProc("PostQuitMessage")
	getSystemMetrics       = trayUser32.NewProc("GetSystemMetrics")
	createIconFromResource = trayUser32.NewProc("CreateIconFromResourceEx")
	destroyIcon            = trayUser32.NewProc("DestroyIcon")
	createPopupMenu        = trayUser32.NewProc("CreatePopupMenu")
	destroyMenu            = trayUser32.NewProc("DestroyMenu")
	appendMenu             = trayUser32.NewProc("AppendMenuW")
	trackPopupMenu         = trayUser32.NewProc("TrackPopupMenu")
	endMenu                = trayUser32.NewProc("EndMenu")
	setForegroundWindow    = trayUser32.NewProc("SetForegroundWindow")
	getCursorPos           = trayUser32.NewProc("GetCursorPos")
	notifyIcon             = trayShell32.NewProc("Shell_NotifyIconW")
	notifyIconGetRect      = trayShell32.NewProc("Shell_NotifyIconGetRect")
	trayWindows            sync.Map // HWND to *windowsTray, accessed on the window's thread
	trayClass              = sync.OnceValues(registerTrayClass)
)

type trayWindowClass struct {
	Size, Style                        uint32
	WindowProc                         uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background windows.Handle
	MenuName, ClassName                *uint16
	SmallIcon                          windows.Handle
}

type trayPoint struct{ X, Y int32 }

type trayMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          trayPoint
	Private        uint32
}

type trayIconData struct {
	Size        uint32
	Window      uintptr
	ID, Flags   uint32
	Callback    uint32
	Icon        uintptr
	Tip         [128]uint16
	State, Mask uint32
	Info        [256]uint16
	Version     uint32
	InfoTitle   [64]uint16
	InfoFlags   uint32
	GUID        windows.GUID
	BalloonIcon uintptr
}

type trayIconIdentifier struct {
	Size   uint32
	Window uintptr
	ID     uint32
	GUID   windows.GUID
}

type windowsTray struct {
	open, quit     func()
	data           trayIconData
	menu           uintptr
	taskbarCreated uint32
	added          bool
	menuOpen       bool
	closing        bool
	destroyed      bool
}

func startDesktopTray(open, quit func()) (func(), error) {
	type startup struct {
		window uintptr
		err    error
	}
	ready := make(chan startup, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		tray := windowsTray{open: open, quit: quit}
		err := tray.create()
		if err != nil {
			ready <- startup{err: err}
			return
		}
		window := tray.data.Window
		defer tray.destroy()
		// Keep listening for TaskbarCreated if Explorer is still starting.
		ready <- startup{window: window, err: tray.addIcon()}
		var message trayMessage
		for {
			result, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
			if int32(result) <= 0 {
				return
			}
			translateMessage.Call(uintptr(unsafe.Pointer(&message)))
			dispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
		}
	}()
	started := <-ready
	if started.window == 0 {
		return nil, started.err
	}
	return sync.OnceFunc(func() {
		select {
		case <-done:
			return
		default:
		}
		if posted, _, _ := postMessage.Call(started.window, wmClose, 0, 0); posted != 0 {
			<-done
		}
	}), started.err
}

func registerTrayClass() (windows.Handle, error) {
	var instance windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &instance); err != nil {
		return 0, err
	}
	class := trayWindowClass{
		WindowProc: windows.NewCallback(trayWindowProc),
		Instance:   instance,
		ClassName:  windows.StringToUTF16Ptr(trayClassName),
	}
	class.Size = uint32(unsafe.Sizeof(class))
	if result, _, err := registerWindowClass.Call(uintptr(unsafe.Pointer(&class))); result == 0 {
		return 0, fmt.Errorf("register tray window: %w", err)
	}
	return instance, nil
}

func (tray *windowsTray) create() error {
	instance, err := trayClass()
	if err != nil {
		return err
	}
	created, _, err := registerWindowMessage.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("TaskbarCreated"))))
	if created == 0 {
		return fmt.Errorf("register TaskbarCreated: %w", err)
	}
	tray.taskbarCreated = uint32(created)
	tray.data.Icon, err = loadWindowsTrayIcon()
	if err != nil {
		return err
	}
	menu, _, err := createPopupMenu.Call()
	if menu == 0 {
		tray.destroy()
		return fmt.Errorf("create tray menu: %w", err)
	}
	tray.menu = menu
	if err := tray.addMenuItems(); err != nil {
		tray.destroy()
		return err
	}
	window, _, err := createWindow.Call(wsExToolWindow, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(trayClassName))),
		uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("云桥lite"))), 0, 0, 0, 0, 0, 0, 0, uintptr(instance), 0)
	if window == 0 {
		tray.destroy()
		return fmt.Errorf("create tray window: %w", err)
	}
	tray.data.Size = uint32(unsafe.Sizeof(tray.data))
	tray.data.Window = window
	tray.data.ID = trayIconID
	tray.data.Callback = trayCallback
	tray.data.Flags = nifMessage | nifIcon | nifTip | nifShowTip
	tray.data.Version = 4
	copy(tray.data.Tip[:], windows.StringToUTF16("云桥lite"))
	trayWindows.Store(window, tray)
	return nil
}

func (tray *windowsTray) addMenuItems() error {
	for _, item := range []struct {
		id    uintptr
		title string
	}{{trayOpen, "打开工作台"}, {trayQuit, "退出云桥lite"}} {
		if result, _, err := appendMenu.Call(tray.menu, 0, item.id, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(item.title)))); result == 0 {
			return fmt.Errorf("add tray menu item: %w", err)
		}
	}
	return nil
}

func (tray *windowsTray) addIcon() error {
	if !tray.notify(nimAdd) {
		return errors.New("cannot add notification area icon")
	}
	tray.added = true
	if !tray.notify(nimSetVersion) {
		tray.removeIcon()
		return errors.New("cannot set notification area icon version")
	}
	return nil
}

func (tray *windowsTray) notify(action uintptr) bool {
	result, _, _ := notifyIcon.Call(action, uintptr(unsafe.Pointer(&tray.data)))
	return result != 0
}

func (tray *windowsTray) removeIcon() {
	if tray.added {
		tray.notify(nimDelete)
		tray.added = false
	}
}

func (tray *windowsTray) destroy() {
	if tray.data.Window != 0 {
		if !tray.destroyed {
			destroyWindow.Call(tray.data.Window)
		}
		trayWindows.Delete(tray.data.Window)
	}
	if tray.menu != 0 {
		destroyMenu.Call(tray.menu)
	}
	if tray.data.Icon != 0 {
		destroyIcon.Call(tray.data.Icon)
	}
}

func trayWindowProc(window uintptr, message uint32, wParam, lParam uintptr) uintptr {
	if state, ok := trayWindows.Load(window); ok {
		tray := state.(*windowsTray)
		switch message {
		case tray.taskbarCreated:
			if !tray.closing {
				tray.removeIcon()
				_ = tray.addIcon()
			}
			return 0
		case trayCallback:
			if !tray.closing && uint16(lParam>>16) == trayIconID {
				switch uint16(lParam) {
				case wmContextMenu:
					tray.showMenu()
				case wmLeftUp, ninKeySelect:
					go tray.open()
				}
			}
			return 0
		case wmClose:
			tray.closing = true
			if tray.menuOpen {
				endMenu.Call()
			} else {
				destroyWindow.Call(window)
			}
			return 0
		case wmDestroy:
			tray.removeIcon()
			tray.destroyed = true
			postQuitMessage.Call(0)
			return 0
		}
	}
	result, _, _ := defaultWindowProc.Call(window, uintptr(message), wParam, lParam)
	return result
}

func (tray *windowsTray) showMenu() {
	if tray.menuOpen {
		return
	}
	window := tray.data.Window
	var point trayPoint
	var rect struct{ Left, Top, Right, Bottom int32 }
	id := trayIconIdentifier{Window: window, ID: trayIconID}
	id.Size = uint32(unsafe.Sizeof(id))
	result, _, _ := notifyIconGetRect.Call(uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&rect)))
	if int32(result) >= 0 {
		point = trayPoint{X: (rect.Left + rect.Right) / 2, Y: rect.Top}
	} else {
		getCursorPos.Call(uintptr(unsafe.Pointer(&point)))
	}
	setForegroundWindow.Call(window)
	tray.menuOpen = true
	command, _, _ := trackPopupMenu.Call(tray.menu, tpmReturnCmd|tpmNoNotify|tpmRightButton,
		uintptr(point.X), uintptr(point.Y), 0, window, 0)
	tray.menuOpen = false
	if tray.closing {
		destroyWindow.Call(window)
		return
	}
	postMessage.Call(window, wmNull, 0, 0)
	tray.notify(nimSetFocus)
	switch command {
	case trayOpen:
		go tray.open()
	case trayQuit:
		tray.quit()
	}
}

func loadWindowsTrayIcon() (uintptr, error) {
	size, _, _ := getSystemMetrics.Call(smCXSmallIcon)
	frame := iconFrame(windowsTrayIcon, int(size))
	if len(frame) == 0 {
		return 0, errors.New("invalid tray icon")
	}
	// CreateIconFromResourceEx requires DWORD-aligned resource data.
	bits := make([]uint32, (len(frame)+3)/4)
	copy(unsafe.Slice((*byte)(unsafe.Pointer(&bits[0])), len(frame)), frame)
	icon, _, err := createIconFromResource.Call(uintptr(unsafe.Pointer(&bits[0])), uintptr(len(frame)), 1, 0x00030000, size, size, 0)
	if icon == 0 {
		return 0, fmt.Errorf("load tray icon: %w", err)
	}
	return icon, nil
}

func iconFrame(ico []byte, size int) []byte {
	const headerSize, entrySize = 6, 16
	if len(ico) < headerSize || binary.LittleEndian.Uint32(ico[:4]) != 0x00010000 {
		return nil
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if len(ico) < headerSize+count*entrySize {
		return nil
	}
	var best []byte
	bestWidth := 0
	for offset := headerSize; offset < headerSize+count*entrySize; offset += entrySize {
		entry := ico[offset : offset+entrySize]
		width := int(entry[0])
		if width == 0 {
			width = 256
		}
		length := uint64(binary.LittleEndian.Uint32(entry[8:12]))
		start := uint64(binary.LittleEndian.Uint32(entry[12:16]))
		if length == 0 || start+length > uint64(len(ico)) {
			continue
		}
		// Prefer the smallest frame that needs no upscaling, or the largest available.
		if best == nil || (bestWidth < size && width > bestWidth) || (width >= size && width < bestWidth) {
			best = ico[start : start+length]
			bestWidth = width
		}
	}
	return best
}
