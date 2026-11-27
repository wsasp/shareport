package publish

import (
	"errors"
	"runtime"
	"sync"

	"golang.org/x/sys/windows"
)

// One recursive handle avoids keeping descendant directories open. On Windows,
// open descendants can prevent Explorer and other callers from renaming a tree.
type treeWatch struct {
	path, key string
	mu        sync.Mutex
	closed    bool
	handle    windows.Handle
	done      chan struct{}
}

func watchTree(path, key string, notify func()) (*treeWatch, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, err
	}
	id, err := handleStamp(handle)
	if err != nil || id.key != key {
		windows.CloseHandle(handle)
		return nil, errSource
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	watch := &treeWatch{path: path, key: key, handle: handle, done: make(chan struct{})}
	go watch.run(event, notify)
	return watch, nil
}

func (w *treeWatch) run(event windows.Handle, notify func()) {
	defer func() {
		w.mu.Lock()
		windows.CloseHandle(w.handle)
		close(w.done)
		w.mu.Unlock()
	}()
	defer windows.CloseHandle(event)
	buffer := make([]byte, 64<<10)
	overlap := &windows.Overlapped{}
	var pin runtime.Pinner
	pin.Pin(&buffer[0])
	pin.Pin(overlap)
	defer pin.Unpin()
	for {
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return
		}
		_ = windows.ResetEvent(event)
		*overlap = windows.Overlapped{HEvent: event}
		const changes = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
			windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE |
			windows.FILE_NOTIFY_CHANGE_ATTRIBUTES | windows.FILE_NOTIFY_CHANGE_SECURITY
		err := windows.ReadDirectoryChanges(w.handle, &buffer[0], uint32(len(buffer)), true, changes, nil, overlap, 0)
		w.mu.Unlock()
		if err == nil || errors.Is(err, windows.ERROR_IO_PENDING) {
			var received uint32
			err = windows.GetOverlappedResult(w.handle, overlap, &received, true)
		}
		if err == nil || errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) {
			notify()
			continue
		}
		return // Parent notification or the periodic scan reattaches an invalidated handle.
	}
}

func (w *treeWatch) close() {
	w.mu.Lock()
	w.closed = true
	select {
	case <-w.done:
	default:
		_ = windows.CancelIoEx(w.handle, nil)
	}
	w.mu.Unlock()
	<-w.done
}

func (w *treeWatch) matches(n node) bool {
	select {
	case <-w.done:
		return false
	default:
		return w.path == n.Anchor && w.key == n.RootKey
	}
}
