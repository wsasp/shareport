package workbench

import (
	"context"
	"errors"
	"io"
	"net"
	"time"
)

func sendControl(conn net.Conn, command string) (byte, error) {
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, command+"\n"); err != nil {
		return 0, err
	}
	var reply [1]byte
	_, err := io.ReadFull(conn, reply[:])
	return reply[0], err
}

func handleControl(ctx context.Context, pipe net.Listener, launch func() error, stop func()) {
	for {
		conn, err := pipe.Accept()
		if err != nil {
			return
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		var request [5]byte
		if _, err := io.ReadFull(conn, request[:]); err == nil {
			switch string(request[:]) {
			case "open\n":
				reply := "0"
				if ctx.Err() == nil && launch() == nil {
					reply = "1"
				}
				_, _ = io.WriteString(conn, reply)
			case "stop\n":
				_, _ = io.WriteString(conn, "1")
				stop()
			default:
				_, _ = io.WriteString(conn, "0")
			}
		}
		_ = conn.Close()
	}
}

var (
	ErrLegacyProcess   = errors.New("请先退出正在运行的旧版云桥lite，再重试。")
	ErrShutdownTimeout = errors.New("云桥lite 仍在退出，请稍后重试。")
	ErrUpgradeBackup   = errors.New("无法备份本机数据，请检查数据目录是否可写。")
)

func ReopenProfile(ctx context.Context, dataDir string) error {
	dir, err := profileDirectory(dataDir)
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := dialProfile(wait, dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	return reopenControl(conn)
}

func reopenControl(conn net.Conn) error {
	reply, err := sendControl(conn, "open")
	if err != nil || reply != '1' {
		return errors.New("无法在现有进程打开工作台，请检查默认浏览器。")
	}
	return nil
}
