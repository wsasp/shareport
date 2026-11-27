package publish

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinDirectoryBoundary(t *testing.T) {
	outer := t.TempDir()
	mapped := filepath.Join(outer, "映射")
	if err := os.Mkdir(mapped, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outer, "原文件.txt")
	writeSource(t, outside, []byte("private"))
	if err := os.Symlink(outside, filepath.Join(mapped, "链接.txt")); err != nil {
		t.Fatal(err)
	}
	root, key, err := verifiedRoot(mapped, "")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if file, _, _, err := exactFile(root, mapped, "链接.txt"); !errors.Is(err, errSource) {
		if file != nil {
			file.Close()
		}
		t.Fatalf("accepted symlink: %v", err)
	}
	if file, _, _, err := exactFile(root, mapped, "../原文件.txt"); !errors.Is(err, errSource) {
		if file != nil {
			file.Close()
		}
		t.Fatalf("accepted path outside root: %v", err)
	}
	keys, err := mappingPathKey(root)
	if err != nil {
		t.Fatal(err)
	}
	if keys("café.txt") != keys("cafe\u0301.txt") {
		t.Fatal("Unicode aliases use different permission keys")
	}
	if err := os.Rename(mapped, mapped+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mapped, 0700); err != nil {
		t.Fatal(err)
	}
	if other, _, err := verifiedRoot(mapped, key); !errors.Is(err, errSource) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("accepted replacement directory: %v", err)
	}
}

func TestDarwinStagedReceiptDeletion(t *testing.T) {
	for _, correct := range []bool{false, true} {
		label := "replacement preserved"
		if correct {
			label = "interrupted deletion resumed"
		}
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			original := filepath.Join(dir, "收件.txt")
			writeSource(t, original, []byte("original"))
			root, targetKey, err := verifiedRoot(dir, "")
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			originalFile, _, identity, err := exactFile(root, dir, filepath.Base(original))
			if err != nil {
				t.Fatal(err)
			}
			originalFile.Close()
			item := receipt{ID: "ABCDEFGHIJKLMNOPQRSTUVWXY2", Name: filepath.Base(original), Target: dir, targetKey: targetKey, fileKey: identity.key}
			stageDir := filepath.Join(dir, stagePrefix+"delete-"+item.ID)
			if err := os.Mkdir(stageDir, 0700); err != nil {
				t.Fatal(err)
			}
			stageFile := filepath.Join(stageDir, "file")
			if correct {
				if err := os.Rename(original, stageFile); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(original, original+".moved"); err != nil {
					t.Fatal(err)
				}
				writeSource(t, stageFile, []byte("unrelated staged file"))
			}
			writeSource(t, original, []byte("replacement at original path"))
			err = deleteReceiptFile(item)
			if correct {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(stageDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staging remains: %v", err)
				}
			} else {
				if err == nil {
					t.Fatal("unrelated staged file was deleted")
				}
				if data, err := os.ReadFile(stageFile); err != nil || string(data) != "unrelated staged file" {
					t.Fatalf("staged file was altered: %q, %v", data, err)
				}
			}
			if data, err := os.ReadFile(original); err != nil || string(data) != "replacement at original path" {
				t.Fatalf("replacement was altered: %q, %v", data, err)
			}
		})
	}
}

func TestDarwinUploadMoveDoesNotReplace(t *testing.T) {
	f := newFixture(t)
	receiver := newReceiverFixture(t, f, f.source, "")
	contents := []byte("upload")
	path := receiver.create("交付.txt", "11223344556677889900aabbccddeeff", contents, 201)
	receiver.patch(path, contents, 0, 204)
	u, err := f.p.store.upload(t.Context(), filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	target, stage, err := u.roots()
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	defer stage.Close()
	existing := filepath.Join(f.source, u.name)
	writeSource(t, existing, []byte("existing"))
	if err := moveUploadFile(target, stage, u, u.name); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("expected atomic no-replace conflict: %v", err)
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "existing" {
		t.Fatalf("existing file was altered: %q, %v", data, err)
	}
}
