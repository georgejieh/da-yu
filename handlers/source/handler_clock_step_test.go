package source

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/internal/wallclock"
)

func TestHandlerJudgesLeaseOnLeaseClockAfterForwardStep(t *testing.T) {
	var stepped time.Duration
	t.Cleanup(wallclock.SetElapsedSource(func(at time.Time) time.Duration { return time.Duration(at.UnixNano()) - stepped }))
	repository, revision, adapterIdentity, result := sourceFixture(t)
	inner := &sourceAdapter{identity: adapterIdentity, result: result}
	store, _ := artifact.NewMemoryStore(artifact.ProtectionProcessPrivate, 20)
	scope, _ := audit.NewReviewScope("tenant-a", "repo-a", "run-step")
	input, err := NewInput(repository, revision, adapterIdentity)
	if err != nil {
		t.Fatal(err)
	}
	inputArtifact, err := NewInputArtifact(scope, input, artifact.ClassificationConfidential, artifact.ProtectionProcessPrivate, []string{strings.Repeat("d", 64)}, time.UnixMilli(100), time.UnixMilli(10000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), inputArtifact, time.UnixMilli(100)); err != nil {
		t.Fatal(err)
	}
	// The handler reads the wall clock after it jumped an hour while a second passed.
	handler, err := NewHandler(store, inner, fixedClock{at: time.UnixMilli(102).Add(time.Hour + time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	// The lease is claimed at 102 ms and received at once, before the jump.
	request := taskExecutionRequest(t, scope, inputArtifact.Identity(), handler.HandlerIdentity())
	clock := controlplane.NewReceiptClock(request.Plan(), request.Lease(), time.UnixMilli(102))
	stepped = time.Hour

	if completion := handler.Execute(context.Background(), request); completion.Status() == controlplane.TaskCompletionSucceeded || inner.calls != 0 {
		t.Fatalf("on the wall clock the lease had expired, completion=%#v", completion)
	}
	completion := handler.Execute(context.Background(), request.WithLeaseClock(clock))
	if completion.Status() != controlplane.TaskCompletionSucceeded || completion.Validate() != nil || inner.calls != 1 {
		t.Fatalf("completion=%#v calls=%d", completion, inner.calls)
	}
}
