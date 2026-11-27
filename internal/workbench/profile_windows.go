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
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"shareportlite/internal/publish"
)

func profileDirectory(dir string) (string, error) {
	if dir == "" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			return "", errors.New("无法定位当前用户的 Windows 数据目录。")
		}
		dir = filepath.Join(base, "SharePortLite")
	}
	return filepath.Abs(dir)
}

func profilePipe(dir string) (string, *winio.PipeConfig, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, err
	}
	sid := user.User.Sid.String()
	key := sha256.Sum256([]byte(sid + "\x00" + strings.ToLower(dir)))
	name := fmt.Sprintf("\\\\.\\pipe\\SharePortLite-%x", key[:16])
	return name, &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"}, nil
}

func workbenchPipe(ctx context.Context, dir string, background bool) (net.Listener, bool, error) {
	name, config, err := profilePipe(dir)
	if err != nil {
		return nil, false, err
	}
	pipe, err := winio.ListenPipe(name, config)
	if err == nil {
		return pipe, false, nil
	}
	dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, dialErr := winio.DialPipeContext(dialCtx, name)
	if dialErr != nil {
		return nil, false, err
	}
	defer conn.Close()
	if background {
		return nil, true, nil
	}
	return nil, true, reopenControl(conn)
}

// StopProfile waits for the existing process to release its profile. Setup can
// then snapshot the database while holding the same lock as the workbench.
func StopProfile(ctx context.Context, dataDir string, backup bool) error {
	dir, err := profileDirectory(dataDir)
	if err != nil {
		return err
	}
	name, config, err := profilePipe(dir)
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	guard, err := winio.ListenPipe(name, config)
	if err != nil {
		dial, cancelDial := context.WithTimeout(wait, 3*time.Second)
		conn, dialErr := winio.DialPipeContext(dial, name)
		cancelDial()
		if dialErr != nil {
			return ErrShutdownTimeout
		}
		reply, controlErr := sendControl(conn, "stop")
		_ = conn.Close()
		if errors.Is(controlErr, io.EOF) || (controlErr == nil && reply != '1') {
			return ErrLegacyProcess
		}
		if controlErr != nil {
			return ErrShutdownTimeout
		}
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for guard, err = winio.ListenPipe(name, config); err != nil; guard, err = winio.ListenPipe(name, config) {
			select {
			case <-wait.Done():
				return ErrShutdownTimeout
			case <-ticker.C:
			}
		}
	}
	defer guard.Close()
	if backup {
		if err := publish.BackupDatabase(ctx, dir); err != nil {
			writeServiceEvent(dir, "upgrade-backup", "failed")
			return ErrUpgradeBackup
		}
		writeServiceEvent(dir, "upgrade-backup", "ok")
	}
	return nil
}

func dialProfile(ctx context.Context, dir string) (net.Conn, error) {
	name, _, err := profilePipe(dir)
	if err != nil {
		return nil, err
	}
	return winio.DialPipeContext(ctx, name)
}
