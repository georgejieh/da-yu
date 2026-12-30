package checksandbox

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"github.com/georgejieh/da-yu/internal/ownersonly"
)

// The bytes of the lock file. A run holds changeByte while it grants and
// shares useByte until its command ends. Taking grants back holds both, and
// takes changeByte first so that new runs wait for it.
const (
	changeByte = iota
	useByte
)

// removalWait is how long taking grants back waits for running sandboxes.
const removalWait = time.Minute

var errGrantsInUse = errors.New("a sandboxed check is still using the toolchain folders")

// grantLock is one holder's handle to the account's grant lock file.
// Closing it releases what it holds.
type grantLock struct{ file *os.File }

// openGrantLock opens the lock file, one for each Windows account wherever
// the grant record is, because all its runs share the folders' permissions.
// The account's home folder comes from its sign-in, not from the environment.
func openGrantLock() (grantLock, error) {
	account, err := user.Current()
	if err != nil {
		return grantLock{}, err
	}
	if !filepath.IsAbs(account.HomeDir) {
		return grantLock{}, errNoHome
	}
	folder := filepath.Join(account.HomeDir, ".local", "state", "da-yu")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return grantLock{}, err
	}
	file, err := ownersonly.OpenOrCreateFile(filepath.Join(folder, "sandbox-grants.lock"))
	return grantLock{file}, err
}

// lock takes one byte, waiting until it is free or ctx ends.
func (l grantLock) lock(ctx context.Context, offset, flags uint32) error {
	for {
		err := windows.LockFileEx(windows.Handle(l.file.Fd()), flags|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{Offset: offset})
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (l grantLock) unlock(offset uint32) error {
	return windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &windows.Overlapped{Offset: offset})
}

func (l grantLock) close() { _ = l.file.Close() }

// useGrants calls grant while no other run grants or takes back access, and
// returns the function that ends the use of what it granted.
func useGrants(ctx context.Context, grant func() error) (release func(), err error) {
	held, err := openGrantLock()
	if err != nil {
		return nil, err
	}
	if err = held.lock(ctx, changeByte, windows.LOCKFILE_EXCLUSIVE_LOCK); err == nil {
		err = held.lock(ctx, useByte, 0)
	}
	if err == nil {
		err = grant()
	}
	if err == nil {
		err = held.unlock(changeByte)
	}
	if err != nil {
		held.close()
		return nil, err
	}
	return held.close, nil
}

// withoutRuns calls change while no run uses the grants. It fails with
// errGrantsInUse when they are still in use after wait.
func withoutRuns(wait time.Duration, change func() error) error {
	held, err := openGrantLock()
	if err != nil {
		return err
	}
	defer held.close()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for _, offset := range []uint32{changeByte, useByte} {
		if err := held.lock(ctx, offset, windows.LOCKFILE_EXCLUSIVE_LOCK); errors.Is(err, context.DeadlineExceeded) {
			return errGrantsInUse
		} else if err != nil {
			return err
		}
	}
	return change()
}
