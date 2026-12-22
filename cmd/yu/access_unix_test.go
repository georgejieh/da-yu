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

// exposeFileToOthers lets other accounts read path.
func exposeFileToOthers(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o644); err != nil {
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

// makeDirectoryPrivate undoes exposeDirectoryToOthers.
func makeDirectoryPrivate(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// requirePrivateFile fails the test unless path is a file of mode 0600.
func requirePrivateFile(t *testing.T, path string) {
	t.Helper()
	information, err := os.Stat(path)
	if err != nil || information.Mode().Perm() != 0o600 {
		t.Fatalf("file %s=(%v,%v)", path, information, err)
	}
}

// requirePrivateDirectory fails the test unless no other account has any
// access to the directory path.
func requirePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	information, err := os.Stat(path)
	if err != nil || information.Mode().Perm()&0o077 != 0 {
		t.Fatalf("directory %s=(%v,%v)", path, information, err)
	}
}

// requireMode0755OnUnix fails the test unless path has mode 0755. Windows
// has no such mode, so it checks nothing there.
func requireMode0755OnUnix(t *testing.T, path string) {
	t.Helper()
	information, err := os.Stat(path)
	if err != nil || information.Mode().Perm() != 0o755 {
		t.Fatalf("directory %s=(%v,%v)", path, information, err)
	}
}

// requireMode0700 fails the test unless path is a directory of mode 0700.
func requireMode0700(t *testing.T, path string) {
	t.Helper()
	information, err := os.Stat(path)
	if err != nil || information.Mode().Perm() != 0o700 {
		t.Fatalf("directory=(%v,%v)", information, err)
	}
}
