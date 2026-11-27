package workbench

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"shareportlite/internal/macos"
	"shareportlite/internal/publish"
)

func profileDirectory(dir string) (string, error) {
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		folder := "SharePortLite"
		if ReleaseVersion == "development" {
			folder += "-dev"
		}
		dir = filepath.Join(home, "Library", "Application Support", folder)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	// Reject a final symlink and shared profiles. Canonicalize macOS system
	// aliases such as /var only after checking the directory itself.
	if err := checkPrivateDirectory(dir); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func checkPrivateDirectory(path string) error {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || int(stat.Uid) != os.Getuid() || stat.Mode&0077 != 0 {
		return errors.New("本机数据目录及运行目录须由当前用户独占。")
	}
	return nil
}

func profileSocket(dir string) (string, error) {
	// Darwin Unix sockets have a short sun_path. Use a private short directory
	// independent of the profile path, which can have arbitrary length.
	runtimeDir, err := macos.RuntimeDirectory()
	if err != nil {
		return "", err
	}
	if err := checkPrivateDirectory(runtimeDir); err != nil {
		return "", err
	}
	shared := filepath.Join(runtimeDir, "shareport-lite")
	if err := os.Mkdir(shared, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := checkPrivateDirectory(shared); err != nil {
		return "", err
	}
	var stat unix.Stat_t
	if err := unix.Stat(dir, &stat); err != nil {
		return "", err
	}
	// Case and normalization aliases to one APFS directory use the same socket.
	key := sha256.Sum256(fmt.Appendf(nil, "%d:%d", stat.Dev, stat.Ino))
	return filepath.Join(shared, fmt.Sprintf("%x.sock", key[:12])), nil
}

var errProfileBusy = errors.New("云桥lite 本机数据正在使用。")

type profileListener struct {
	*net.UnixListener
	lock *os.File
}

func (l *profileListener) Close() error { return errors.Join(l.UnixListener.Close(), l.lock.Close()) }

func claimProfile(dir string) (*profileListener, error) {
	lockPath := filepath.Join(dir, ".instance.lock")
	fd, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || int(stat.Uid) != os.Getuid() || stat.Mode&0077 != 0 {
		lock.Close()
		return nil, errors.New("无法验证本机服务锁。")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errProfileBusy
		}
		return nil, err
	}
	listener, err := listenProfile(dir)
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &profileListener{UnixListener: listener, lock: lock}, nil
}

func listenProfile(dir string) (*net.UnixListener, error) {
	path, err := profileSocket(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("本机服务通信路径已被占用。")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func dialProfile(ctx context.Context, dir string) (net.Conn, error) {
	path, err := profileSocket(dir)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := dialer.DialContext(ctx, "unix", path)
		if err == nil {
			return conn, nil
		}
		if !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ECONNREFUSED) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func workbenchPipe(ctx context.Context, dir string, background bool) (net.Listener, bool, error) {
	listener, err := claimProfile(dir)
	if !errors.Is(err, errProfileBusy) {
		if err != nil {
			return nil, false, err
		}
		return listener, false, nil
	}
	if background {
		return nil, true, nil
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := dialProfile(wait, dir)
	if err != nil {
		return nil, true, err
	}
	defer conn.Close()
	return nil, true, reopenControl(conn)
}

func StopProfile(ctx context.Context, dataDir string, backup bool) error {
	dir, err := profileDirectory(dataDir)
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	guard, err := claimProfile(dir)
	if errors.Is(err, errProfileBusy) {
		dialCtx, stopDial := context.WithTimeout(wait, 3*time.Second)
		conn, dialErr := dialProfile(dialCtx, dir)
		stopDial()
		if dialErr != nil {
			return ErrShutdownTimeout
		}
		reply, controlErr := sendControl(conn, "stop")
		conn.Close()
		if errors.Is(controlErr, io.EOF) || controlErr == nil && reply != '1' {
			return ErrLegacyProcess
		}
		if controlErr != nil {
			return ErrShutdownTimeout
		}
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			guard, err = claimProfile(dir)
			if !errors.Is(err, errProfileBusy) {
				break
			}
			select {
			case <-wait.Done():
				return ErrShutdownTimeout
			case <-ticker.C:
			}
		}
	}
	if err != nil {
		return err
	}
	defer guard.Close()
	if backup {
		return backupProfile(ctx, dir)
	}
	return nil
}

func backupProfile(ctx context.Context, dir string) error {
	if err := publish.BackupDatabase(ctx, dir); err != nil {
		writeServiceEvent(dir, "upgrade-backup", "failed")
		return ErrUpgradeBackup
	}
	writeServiceEvent(dir, "upgrade-backup", "ok")
	return nil
}
