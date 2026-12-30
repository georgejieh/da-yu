package checksandbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTakingGrantsBackWaitsForRuns(t *testing.T) {
	nothing := func() error { return nil }
	first, err := useGrants(context.Background(), nothing)
	if err != nil {
		t.Fatal(err)
	}
	// The lock is the account's, whatever home folder the environment names.
	t.Setenv("USERPROFILE", filepath.Join(t.TempDir(), "elsewhere"))
	second, err := useGrants(context.Background(), nothing)
	if err != nil {
		t.Fatalf("two runs could not use the grants at once: %v", err)
	}
	first()
	if err := withoutRuns(200*time.Millisecond, func() error { t.Error("the grants were changed during a run"); return nil }); !errors.Is(err, errGrantsInUse) {
		t.Fatalf("error %v, want %v", err, errGrantsInUse)
	}
	second()
	err = withoutRuns(removalWait, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if _, err := useGrants(ctx, nothing); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a run started while the grants were taken back: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestARunThatCannotGrantReleasesTheGrants(t *testing.T) {
	refused := errors.New("refused")
	if _, err := useGrants(context.Background(), func() error { return refused }); !errors.Is(err, refused) {
		t.Fatalf("error %v, want %v", err, refused)
	}
	if err := withoutRuns(removalWait, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}
