package main

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"shareportlite/internal/macos"
	"shareportlite/internal/workbench"
)

const startupFailureNotice = "无法启动云桥lite。请从访达中的应用程序重新打开，或查看本机数据目录中的 logs/service.log。"

//go:embed tray_darwin.png
var macTrayIcon []byte

func init() { runtime.LockOSThread() }

func terminationSignals() []os.Signal { return []os.Signal{os.Interrupt, syscall.SIGTERM} }

func platformRun(ctx context.Context, stop context.CancelFunc, args []string) error {
	if len(args) == 1 && args[0] == "launch-background" {
		bundle := macos.BundlePath()
		if bundle == "" {
			return errors.New("请从已安装的云桥lite 启动后台服务。")
		}
		// LaunchServices owns the new application process. Unregistering the
		// one-shot LaunchAgent therefore does not terminate an active transfer.
		return exec.CommandContext(ctx, "/usr/bin/open", "-g", "-j", "-n", "-a", bundle, "--args", "serve", "--background").Run()
	}
	if len(args) > 0 && args[0] != "serve" && !strings.HasPrefix(args[0], "-") {
		return run(ctx, args)
	}
	if macos.BundlePath() == "" {
		return run(ctx, args)
	}
	background := slices.Contains(args, "--background") || slices.Contains(args, "-background")
	return macos.RunGUI(background, func() error { return run(ctx, args) }, func() {
		_ = workbench.ReopenProfile(ctx, "")
	}, stop)
}

func openDefaultBrowser(address string) error {
	if macos.BundlePath() == "" {
		return exec.Command("/usr/bin/open", address).Run()
	}
	return macos.OpenBrowser(address)
}

func startDesktopTray(open, quit func()) (func(), error) {
	if macos.BundlePath() == "" {
		return nil, nil
	}
	return macos.StartTray(macTrayIcon, open, quit)
}

func showNotice(message string) {
	if macos.BundlePath() != "" {
		macos.Notice(message)
	}
}
