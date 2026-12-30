//go:build unix

package main

import (
	"os"
	"testing"
)

// exposeDirectoryToOthers lets other accounts read and list path.
func exposeDirectoryToOthers(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// makeFileWritableByOthers lets other accounts write path; mode is the
// Unix mode that does it.
func makeFileWritableByOthers(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// makePrivateDirectory creates the directory path, which only this account
// can access.
func makePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// writePrivateFile creates the file path, which only this account can
// access.
func writePrivateFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

// requirePrivateDirectory fails the test unless path is a directory of
// mode 0700.
func requirePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	information, err := os.Lstat(path)
	if err != nil || information.Mode() != os.ModeDir|0o700 {
		t.Fatalf("directory %s=(%v,%v)", path, information, err)
	}
}

// requirePrivateFile fails the test unless path is a file of mode 0600.
func requirePrivateFile(t *testing.T, path string) {
	t.Helper()
	information, err := os.Lstat(path)
	if err != nil || information.Mode() != 0o600 {
		t.Fatalf("file %s=(%v,%v)", path, information, err)
	}
}

// requireDirectoryAccessUnchanged fails the test unless the directory path
// still has the access it was given: mode 0755 when exposed, else 0700.
func requireDirectoryAccessUnchanged(t *testing.T, path string, exposed bool) {
	t.Helper()
	want := os.FileMode(0o700)
	if exposed {
		want = 0o755
	}
	information, err := os.Lstat(path)
	if err != nil || information.Mode().Perm() != want {
		t.Fatalf("directory %s=(%v,%v), want mode %#o", path, information, err, want)
	}
}
