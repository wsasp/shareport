package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"shareportlite/internal/macos"
)

const versionMarker = "installed-version"

func startupCommand(opts Options) string {
	if ReleaseVersion == "development" || opts.DataDir != "" || opts.LANPort != 4176 {
		return ""
	}
	bundle := macos.BundlePath()
	home, _ := os.UserHomeDir()
	parent := filepath.Dir(bundle)
	if parent != "/Applications" && (home == "" || parent != filepath.Join(home, "Applications")) {
		return ""
	}
	return bundle
}

func readStartup(command string) (startupStatus, error) {
	if command == "" {
		return startupStatus{}, nil
	}
	status := macos.ReadStartup()
	return startupStatus{
		Available:        status != macos.StartupNotFound,
		Enabled:          status == macos.StartupEnabled,
		RequiresApproval: status == macos.StartupRequiresApproval,
	}, nil
}

func setStartup(_ string, enabled bool) error {
	if err := macos.SetStartup(enabled); err != nil {
		if enabled && macos.ReadStartup() == macos.StartupRequiresApproval {
			return errStartupApproval
		}
		return err
	}
	return nil
}

func prepareProfile(ctx context.Context, dir string) error {
	if ReleaseVersion == "development" {
		return nil
	}
	marker, err := os.ReadFile(filepath.Join(dir, versionMarker))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrUpgradeBackup
	}
	if string(marker) == ReleaseVersion {
		return nil
	}
	return backupProfile(ctx, dir)
}

func markProfileVersion(dir string) error {
	if ReleaseVersion == "development" {
		return nil
	}
	path := filepath.Join(dir, versionMarker)
	if version, _ := os.ReadFile(path); string(version) == ReleaseVersion {
		return nil
	}
	file, err := os.CreateTemp(dir, ".version-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(ReleaseVersion)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
