package macos

/*
#cgo CFLAGS: -mmacosx-version-min=15.0 -fobjc-arc
#cgo LDFLAGS: -mmacosx-version-min=15.0 -framework AppKit -framework CoreServices -framework Security -framework ServiceManagement
#include <stdlib.h>
#include "native.h"
*/
import "C"

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/cgo"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var gui struct {
	running atomic.Bool
	start   func()
	reopen  func()
	quit    func()
}

// RunGUI must be called on the initial OS thread. The service runs off the
// AppKit thread so requests can dispatch dialogs and browser launches to it.
func RunGUI(background bool, run func() error, reopen, quit func()) error {
	done := make(chan error, 1)
	gui.start = func() {
		gui.running.Store(true)
		go func() {
			done <- run()
			C.SPStopGUI()
		}()
	}
	gui.reopen, gui.quit = reopen, quit
	C.SPRunGUI(boolInt(background))
	gui.running.Store(false)
	return <-done
}

//export goSPReady
func goSPReady() { gui.start() }

//export goSPReopen
func goSPReopen() { go gui.reopen() }

//export goSPQuit
func goSPQuit() { gui.quit() }

type trayActions struct{ open, quit func() }

// StartTray is called from the workbench goroutine while the AppKit loop runs.
func StartTray(icon []byte, open, quit func()) (func(), error) {
	if !gui.running.Load() {
		return nil, errors.New("AppKit is not running")
	}
	callback := cgo.NewHandle(trayActions{open: open, quit: quit})
	if C.SPStartTray(unsafe.Pointer(unsafe.SliceData(icon)), C.int(len(icon)), C.uintptr_t(callback)) == 0 {
		callback.Delete()
		return nil, errors.New("cannot add macOS menu bar icon")
	}
	return func() {
		C.SPStopTray()
		callback.Delete()
	}, nil
}

//export goSPTrayOpen
func goSPTrayOpen(handle C.uintptr_t) { go cgo.Handle(handle).Value().(trayActions).open() }

//export goSPTrayQuit
func goSPTrayQuit(handle C.uintptr_t) { cgo.Handle(handle).Value().(trayActions).quit() }

func OpenBrowser(address string) error {
	if !gui.running.Load() {
		return errors.New("AppKit is not running")
	}
	url := C.CString(address)
	defer C.free(unsafe.Pointer(url))
	if C.SPOpenBrowser(url) == 0 {
		return errors.New("无法打开默认浏览器。")
	}
	return nil
}

func Notice(message string) {
	value := C.CString(message)
	defer C.free(unsafe.Pointer(value))
	C.SPNotice(value)
}

func BundlePath() string {
	path := C.SPBundlePath()
	defer C.free(unsafe.Pointer(path))
	return C.GoString(path)
}

func RuntimeDirectory() (string, error) {
	path := C.SPRuntimeDirectory()
	if path == nil {
		return "", errors.New("无法定位当前用户的运行目录。")
	}
	defer C.free(unsafe.Pointer(path))
	return C.GoString(path), nil
}

func boolInt(value bool) C.int {
	if value {
		return 1
	}
	return 0
}

func ChoosePaths(title string, folder, multiple bool) ([]string, error) {
	if !gui.running.Load() {
		return nil, errors.New("AppKit is not running")
	}
	name := C.CString(title)
	defer C.free(unsafe.Pointer(name))
	encoded := C.SPChoosePaths(name, boolInt(folder), boolInt(multiple))
	if encoded == nil {
		return nil, errors.New("无法读取所选路径。")
	}
	defer C.free(unsafe.Pointer(encoded))
	var paths []string
	err := json.Unmarshal([]byte(C.GoString(encoded)), &paths)
	return paths, err
}

type StartupStatus int

const (
	StartupDisabled StartupStatus = iota
	StartupEnabled
	StartupRequiresApproval
	StartupNotFound
)

func ReadStartup() StartupStatus { return StartupStatus(C.SPStartupStatus()) }

func SetStartup(enabled bool) error {
	if C.SPSetStartup(boolInt(enabled)) == 0 {
		return errors.New("无法更新登录启动设置。")
	}
	return nil
}

// KeychainKey returns the per-user key for this application. Decryption never
// provisions a replacement when the keychain item is missing.
func KeychainKey(create bool) ([32]byte, error) {
	var key, candidate [32]byte
	if create {
		if _, err := rand.Read(candidate[:]); err != nil {
			return key, err
		}
		defer clear(candidate[:])
	}
	status := C.SPKeychainKey((*C.uchar)(&key[0]), (*C.uchar)(&candidate[0]), boolInt(create))
	if status != 0 {
		return key, fmt.Errorf("无法读取用户钥匙串（%d）", int(status))
	}
	return key, nil
}

func VolumeID(fd int) ([16]byte, error) {
	var id [16]byte
	if errno := C.SPVolumeID(C.int(fd), (*C.uchar)(&id[0])); errno != 0 {
		return id, syscall.Errno(errno)
	}
	if id == ([16]byte{}) {
		return id, errors.New("无法识别卷。")
	}
	return id, nil
}

type Watch struct {
	stream   unsafe.Pointer
	callback cgo.Handle
	invalid  atomic.Bool
}

func WatchTree(path string, notify func()) (*Watch, error) {
	watch := &Watch{}
	callback := cgo.NewHandle(func(rootChanged bool) {
		if rootChanged {
			watch.invalid.Store(true)
		}
		notify()
	})
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	stream := C.SPWatchTree(name, C.uintptr_t(callback))
	if stream == nil {
		callback.Delete()
		return nil, errors.New("无法监听目录变化。")
	}
	watch.stream, watch.callback = stream, callback
	return watch, nil
}

func (w *Watch) Active() bool { return !w.invalid.Load() }

func (w *Watch) Close() {
	C.SPStopWatch(w.stream)
	w.callback.Delete()
}

//export goSPTreeChanged
func goSPTreeChanged(callback C.uintptr_t, rootChanged C.int) {
	cgo.Handle(callback).Value().(func(bool))(rootChanged != 0)
}
