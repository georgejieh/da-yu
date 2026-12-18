//go:build windows

package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/georgejieh/da-yu/internal/ownersonly/ownersonlytest"
)

// exposeDirectoryToOthers lets the Users group read and list path.
func exposeDirectoryToOthers(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.Grant(t, path, ownersonlytest.Users+":(RX)")
}

// exposeFileToOthers lets the Users group read path.
func exposeFileToOthers(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.Grant(t, path, ownersonlytest.Users+":(R)")
}

// makeFileWritableByOthers lets the Users group modify path; the Unix mode
// does not apply.
func makeFileWritableByOthers(t *testing.T, path string, _ os.FileMode) {
	t.Helper()
	ownersonlytest.Grant(t, path, ownersonlytest.Users+":(M)")
}

// makeDirectoryPrivate removes the access that exposeDirectoryToOthers
// granted.
func makeDirectoryPrivate(t *testing.T, path string) {
	t.Helper()
	if output, err := exec.Command("icacls", path, "/remove:g", ownersonlytest.Users).CombinedOutput(); err != nil {
		t.Fatalf("icacls %s /remove:g: %v\n%s", path, err, output)
	}
}

// requirePrivateFile fails the test unless only this account, SYSTEM and
// Administrators can access path.
func requirePrivateFile(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.RequireOwnerOnly(t, path)
}

// requirePrivateDirectory fails the test unless only this account, SYSTEM
// and Administrators can access the directory path.
func requirePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.RequireOwnerOnly(t, path)
}

func requireMode0755OnUnix(*testing.T, string) {}

// requireMode0700 fails the test unless only this account, SYSTEM and
// Administrators can access the directory path.
func requireMode0700(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.RequireOwnerOnly(t, path)
}
