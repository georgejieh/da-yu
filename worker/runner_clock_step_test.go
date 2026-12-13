package worker

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/controlplane"
	"github.com/georgejieh/da-yu/internal/wallclock"
)

// steppedClock is the system clock moved by the steps a test takes, as a
// clock correction or waking from sleep moves it.
type steppedClock struct{ offset atomic.Int64 }

func (c *steppedClock) Now() time.Time       { return time.Now().UTC().Add(time.Duration(c.offset.Load())) }
func (c *steppedClock) step(d time.Duration) { c.offset.Add(int64(d)) }

// renewalCountingControl counts the renewals its local control accepts.
type renewalCountingControl struct {
	*LocalControl
	renewals atomic.Int32
}

func (c *renewalCountingControl) RenewTaskLease(ctx context.Context, scope audit.ReviewScope, lease controlplane.TaskLease) (controlplane.TaskLease, error) {
	renewed, err := c.LocalControl.RenewTaskLease(ctx, scope, lease)
	if err == nil {
		c.renewals.Add(1)
	}
	return renewed, err
}

// steppingHandler steps the clock an hour forward as it starts, waits for two
// renewals, and succeeds if its lease is still live in lease time.
type steppingHandler struct {
	clock   *steppedClock
	control *renewalCountingControl
}

func (h steppingHandler) HandlerIdentity() string     { return strings.Repeat("d", 64) }
func (h steppingHandler) Kind() controlplane.TaskKind { return controlplane.TaskAcquireSource }
func (h steppingHandler) Execute(ctx context.Context, request controlplane.TaskExecutionRequest) controlplane.TaskCompletion {
	start := h.control.renewals.Load()
	h.clock.step(time.Hour)
	for h.control.renewals.Load() < start+2 {
		select {
		case <-ctx.Done():
			completion, _ := controlplane.NewTaskFailure(controlplane.RunFailureCanceled)
			return completion
		case <-time.After(5 * time.Millisecond):
		}
	}
	if request.LeaseTime(h.clock.Now()).After(request.Lease().ExpiresAt()) {
		completion, _ := controlplane.NewTaskFailure(controlplane.RunFailureResourceLimit)
		return completion
	}
	completion, _ := controlplane.NewTaskSuccess(strings.Repeat("e", 64))
	return completion
}

func TestRunnerRenewsAcrossForwardClockStep(t *testing.T) {
	ctx := context.Background()
	started := time.Now()
	t.Cleanup(wallclock.SetElapsedSource(func(time.Time) time.Duration { return time.Since(started) }))
	clock := &steppedClock{}
	scope, _ := audit.NewReviewScope("tenant-a", "repo-a", "run-clock-step")
	journal := controlplane.NewMemoryRunJournal()
	local, err := NewLocalControl(journal, clock, "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	control := &renewalCountingControl{LocalControl: local}
	handler := steppingHandler{clock: clock, control: control}
	catalog, _ := controlplane.NewTaskHandlerCatalog([]controlplane.TaskHandler{handler})
	plan := workerPlan(t, scope, catalog)
	coordinator, _ := controlplane.NewCoordinator(journal)
	if _, err := coordinator.Open(ctx, plan, clock.Now()); err != nil {
		t.Fatal(err)
	}
	runner, err := New(control, catalog, Options{Scope: scope, PollInterval: time.Second, RenewalInterval: 20 * time.Millisecond, ExecutionTimeout: 5 * time.Second, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	// The one-second lease would have expired an hour ago on the wall clock.
	worked, settled, err := runner.RunOnce(ctx)
	if err != nil || !worked || !settled {
		t.Fatalf("run=(%v,%v,%v)", worked, settled, err)
	}
	receipt, err := coordinator.Receipt(ctx, scope)
	task, _ := receipt.Task("source")
	if err != nil || task.Status() != controlplane.TaskRuntimeSucceeded {
		t.Fatalf("source status=%v err=%v", task.Status(), err)
	}
}
