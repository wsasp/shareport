package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	startupKey   = `Software\Microsoft\Windows\CurrentVersion\Run`
	startupValue = "SharePortLite"
)

func startupCommand(opts Options) string {
	if opts.DataDir != "" || opts.LANPort != 4176 {
		return ""
	}
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return ""
	}
	installed := filepath.Join(local, "Programs", "SharePortLite", "shareport-lite.exe")
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(exe, installed) {
		return ""
	}
	return `"` + installed + `" serve --background`
}

func readStartup(command string) (startupStatus, error) {
	status := startupStatus{Available: command != ""}
	if command == "" {
		return status, nil
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, startupKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	defer key.Close()
	value, _, err := key.GetStringValue(startupValue)
	if errors.Is(err, registry.ErrNotExist) {
		return status, nil
	}
	status.Enabled = value == command
	return status, err
}

func setStartup(command string, enabled bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, startupKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if enabled {
		return key.SetStringValue(startupValue, command)
	}
	err = key.DeleteValue(startupValue)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

func prepareProfile(context.Context, string) error { return nil }
func markProfileVersion(string) error              { return nil }
