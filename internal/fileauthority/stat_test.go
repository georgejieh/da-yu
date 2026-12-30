package fileauthority_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/georgejieh/da-yu/internal/fileauthority"
)

func TestLstatReturnsWhatOSLstatReturns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fileauthority.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if got.Name() != want.Name() || got.Mode() != want.Mode() || got.Size() != want.Size() || !os.SameFile(got, want) {
		t.Fatalf("Lstat = %s %v %d, os.Lstat = %s %v %d", got.Name(), got.Mode(), got.Size(), want.Name(), want.Mode(), want.Size())
	}
}

func TestLstatMissingPath(t *testing.T) {
	info, err := fileauthority.Lstat(filepath.Join(t.TempDir(), "missing"))
	if info != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Lstat of a missing path = %v, %v; want nil and fs.ErrNotExist", info, err)
	}
}
