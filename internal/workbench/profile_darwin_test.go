package workbench

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDarwinReclaimsStaleProfileSocket(t *testing.T) {
	dir, err := profileDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previous, err := claimProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	previous.SetUnlinkOnClose(false)
	endpoint := previous.Addr().String()
	if err := previous.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(endpoint); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(endpoint) })
	owner, err := claimProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if another, err := claimProfile(dir); !errors.Is(err, errProfileBusy) {
		if another != nil {
			another.Close()
		}
		t.Fatalf("second profile acquired lock: %v", err)
	}
	info, err := os.Lstat(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("socket permissions: %s", info.Mode())
	}
}

func TestDarwinProfileRejectsSharedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := profileDirectory(dir); err == nil {
		t.Fatal("shared profile accepted")
	}
}
