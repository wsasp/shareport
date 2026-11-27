package main

import (
	"context"
	"golang.org/x/sys/windows"
	"os"
	"shareportlite/internal/workbench"
)

func openDefaultBrowser(address string) error {
	url, err := windows.UTF16PtrFromString(address)
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	err = windows.ShellExecute(0, verb, url, nil, nil, windows.SW_SHOWNORMAL)
	if err != nil && workbench.ReleaseVersion != "development" {
		go showNotice("无法打开默认浏览器。请在 Windows 设置默认浏览器后，再从开始菜单打开云桥lite。")
	}
	return err
}

func showNotice(message string) {
	text, _ := windows.UTF16PtrFromString(message)
	title, _ := windows.UTF16PtrFromString("云桥lite")
	_, _ = windows.MessageBox(0, text, title, windows.MB_ICONERROR)
}

const startupFailureNotice = "无法启动云桥lite。请从开始菜单重试，或查看本机数据目录中的 logs\\service.log。"

func terminationSignals() []os.Signal { return []os.Signal{os.Interrupt} }

func platformRun(ctx context.Context, _ context.CancelFunc, args []string) error {
	return run(ctx, args)
}
