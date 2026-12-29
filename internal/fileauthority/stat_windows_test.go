//go:build windows

package fileauthority_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/georgejieh/da-yu/internal/fileauthority"
)

func TestLstatKeepsIdentityWhenPathIsReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "checked")
	moved := filepath.Join(dir, "moved")
	replacement := filepath.Join(dir, "replacement")
	for _, name := range []string{path, replacement} {
		if err := os.WriteFile(name, []byte(filepath.Base(name)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checked, err := fileauthority.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	plain, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(checked, opened) {
		t.Fatal("Lstat's info matches the file that replaced it at the path")
	}
	original, err := os.Lstat(moved)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(checked, original) {
		t.Fatal("Lstat's info does not match the file it was taken from")
	}
	t.Logf("os.Lstat in the same sequence: os.SameFile with the replacement = %v", os.SameFile(plain, opened))
}
