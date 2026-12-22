//go:build windows

package main

import (
	"os"
	"testing"

	"github.com/georgejieh/da-yu/internal/ownersonly"
	"github.com/georgejieh/da-yu/internal/ownersonly/ownersonlytest"
)

// exposeDirectoryToOthers lets the Users group read and list path.
func exposeDirectoryToOthers(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.Grant(t, path, ownersonlytest.Users+":(RX)")
}

// makeFileWritableByOthers lets the Users group modify path; the Unix mode
// does not apply.
func makeFileWritableByOthers(t *testing.T, path string, _ os.FileMode) {
	t.Helper()
	ownersonlytest.Grant(t, path, ownersonlytest.Users+":(M)")
}

// makePrivateDirectory creates the owner-only directory path.
func makePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	if err := ownersonly.Mkdir(path); err != nil {
		t.Fatal(err)
	}
}

// writePrivateFile creates the owner-only file path.
func writePrivateFile(t *testing.T, path string, content []byte) {
	t.Helper()
	file, err := ownersonly.CreateFile(path, os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// requirePrivateDirectory fails the test unless only this account, SYSTEM
// and Administrators can access the directory path.
func requirePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.RequireOwnerOnly(t, path)
}

// requirePrivateFile fails the test unless only this account, SYSTEM and
// Administrators can access path.
func requirePrivateFile(t *testing.T, path string) {
	t.Helper()
	ownersonlytest.RequireOwnerOnly(t, path)
}

// requireDirectoryAccessUnchanged fails the test unless path is owner-only
// when it was not exposed, and is not owner-only when it was.
func requireDirectoryAccessUnchanged(t *testing.T, path string, exposed bool) {
	t.Helper()
	if !exposed {
		ownersonlytest.RequireOwnerOnly(t, path)
		return
	}
	if err := ownersonly.CheckPath(path, nil, ownersonly.Rule{Owner: ownersonly.OwnerCurrentUser, Others: ownersonly.OthersNone}); err == nil {
		t.Fatalf("%s is owner-only but was exposed to other accounts", path)
	}
}
