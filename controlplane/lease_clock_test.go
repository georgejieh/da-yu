package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/wallclock"
)

// wallSteps moves the wall clock away from elapsed time, as a clock
// correction or waking from sleep does: elapsed time is the wall reading less
// the steps taken so far.
type wallSteps struct{ total atomic.Int64 }

func stepWallClock(t *testing.T) *wallSteps {
	t.Helper()
	steps := &wallSteps{}
	t.Cleanup(wallclock.SetElapsedSource(func(at time.Time) time.Duration {
		return time.Duration(at.UnixNano() - steps.total.Load())
	}))
	return steps
}

func (s *wallSteps) step(d time.Duration) { s.total.Add(int64(d)) }

var leaseClockOpened = time.UnixMilli(1_800_000_000_000)

// openClaimedRun opens plan and claims its source task two seconds later.
func openClaimedRun(t *testing.T, journal RunJournal, plan ReviewRunPlan) (*Coordinator, TaskLease) {
	t.Helper()
	coordinator, err := NewCoordinator(journal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.Open(context.Background(), plan, leaseClockOpened); err != nil {
		t.Fatal(err)
	}
	task, _ := plan.Task("source")
	lease, acquired, err := coordinator.ClaimTask(context.Background(), plan, "source", task.HandlerIdentity(), "worker", leaseClockOpened.Add(2*time.Second))
	if err != nil || !acquired {
		t.Fatalf("claim acquired=%v err=%v", acquired, err)
	}
	return coordinator, lease
}

func TestForwardClockStepDoesNotExpireRenewingLease(t *testing.T) {
	ctx := context.Background()
	steps := stepWallClock(t)
	plan := clockStepPlanFor(t, "run-forward-step")
	journal := NewMemoryRunJournal()
	coordinator, lease := openClaimedRun(t, journal, plan)
	claimedAt := leaseClockOpened.Add(2 * time.Second)

	// The wall clock jumps two hours, far past the one-minute lease, while ten
	// seconds pass.
	steps.step(2 * time.Hour)
	wall := claimedAt.Add(2*time.Hour + 10*time.Second)
	renewed, _, err := coordinator.RenewTaskLease(ctx, plan, lease, wall)
	if err != nil || !renewed.ExpiresAt().Equal(claimedAt.Add(10*time.Second+time.Minute)) {
		t.Fatalf("renewal after step expires=%v err=%v", renewed.ExpiresAt(), err)
	}
	task, _ := plan.Task("source")
	if _, acquired, err := coordinator.ClaimTask(ctx, plan, "source", task.HandlerIdentity(), "other", wall.Add(time.Second)); err != nil || acquired {
		t.Fatalf("claim of a live lease acquired=%v err=%v", acquired, err)
	}
	completion, _ := NewTaskSuccess(strings.Repeat("e", 64))
	if _, err := coordinator.CompleteTask(ctx, plan, renewed, completion, wall.Add(20*time.Second)); err != nil {
		t.Fatalf("completion after step: %v", err)
	}
	events, err := journal.Read(ctx, plan.Scope(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReplayReviewRun(plan, events); err != nil {
		t.Fatalf("replay after step: %v", err)
	}
	// Recorded times trail the wall clock by the step.
	if last := events[len(events)-1]; !last.OccurredAt().Equal(claimedAt.Add(30 * time.Second)) {
		t.Fatalf("completion recorded at %v", last.OccurredAt())
	}
}

// A refused transition records nothing: a renewal read after the lease ended
// leaves the journal and the run's lease time as they were, and a renewal read
// within the lease then succeeds at its own time.
func TestRefusedTransitionLeavesLeaseTimeAndJournal(t *testing.T) {
	ctx := context.Background()
	plan := clockStepPlanFor(t, "run-refused")
	journal := NewMemoryRunJournal()
	coordinator, lease := openClaimedRun(t, journal, plan)
	claimedAt := leaseClockOpened.Add(2 * time.Second)
	before, _, err := journal.Head(ctx, plan.Scope())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := coordinator.RenewTaskLease(ctx, plan, lease, lease.ExpiresAt().Add(time.Second)); !errors.Is(err, ErrRunTransitionLeaseMismatch) {
		t.Fatalf("renewal after the lease ended: %v", err)
	}
	if after, _, err := journal.Head(ctx, plan.Scope()); err != nil || after.Identity() != before.Identity() {
		t.Fatalf("the refused renewal changed the journal: %v", err)
	}
	renewed, _, err := coordinator.RenewTaskLease(ctx, plan, lease, claimedAt.Add(10*time.Second))
	if err != nil || !renewed.ExpiresAt().Equal(claimedAt.Add(10*time.Second+time.Minute)) {
		t.Fatalf("renewal within the lease expires=%v err=%v", renewed.ExpiresAt(), err)
	}
}

func TestForwardThenBackwardStepExpiresLeaseOnElapsedTime(t *testing.T) {
	ctx := context.Background()
	steps := stepWallClock(t)
	plan := clockStepPlanFor(t, "run-forward-backward")
	coordinator, lease := openClaimedRun(t, NewMemoryRunJournal(), plan)
	claimedAt := leaseClockOpened.Add(2 * time.Second)

	steps.step(time.Hour)
	renewed, _, err := coordinator.RenewTaskLease(ctx, plan, lease, claimedAt.Add(time.Hour+10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// The clock is then set back three hours, two before where it started.
	steps.step(-3 * time.Hour)
	back := claimedAt.Add(-2 * time.Hour)
	renewed, _, err = coordinator.RenewTaskLease(ctx, plan, renewed, back.Add(20*time.Second))
	if err != nil || !renewed.ExpiresAt().Equal(claimedAt.Add(20*time.Second+time.Minute)) {
		t.Fatalf("renewal after both steps expires=%v err=%v", renewed.ExpiresAt(), err)
	}
	// Without another renewal the lease ends a minute of elapsed time later.
	state, err := coordinator.Advance(ctx, plan, back.Add(79*time.Second))
	if runtime, _ := state.Task("source"); err != nil || runtime.Status() != TaskRuntimeLeased {
		t.Fatalf("before the minute status=%v err=%v", runtime.Status(), err)
	}
	state, err = coordinator.Advance(ctx, plan, back.Add(80*time.Second))
	runtime, _ := state.Task("source")
	if err != nil || runtime.Status() != TaskRuntimeFailed || runtime.Failure() != RunFailureResourceLimit || !state.LastOccurredAt().Equal(renewed.ExpiresAt()) {
		t.Fatalf("after the minute status=%v recorded=%v err=%v", runtime.Status(), state.LastOccurredAt(), err)
	}
}

// A reading records nothing, so a later reading can be earlier, but never
// earlier than an event the clock is held to.
func TestRunClockReadingRecordsNothing(t *testing.T) {
	clock := newRunClock(leaseClockOpened, leaseClockOpened)
	late, early := leaseClockOpened.Add(time.Minute), leaseClockOpened.Add(time.Second)
	if got := clock.At(late); !got.Equal(late) {
		t.Fatalf("late reading=%v", got)
	}
	if got := clock.At(early); !got.Equal(early) {
		t.Fatalf("an earlier reading moved lease time to %v", got)
	}
	clock.hold(late)
	if got := clock.At(early); !got.Equal(late) {
		t.Fatalf("reading %v is before the event the clock is held to", got)
	}
}

// A lease clock bound again to a run reads its wall clock on that run, and
// one bound to no run keeps the run it has.
func TestNewLeaseClockReadsOnTheGivenRun(t *testing.T) {
	wall := notificationSupervisorClock{at: leaseClockOpened.Add(time.Minute)}
	run := newRunClock(leaseClockOpened, leaseClockOpened)
	run.hold(leaseClockOpened.Add(time.Hour))
	for _, clock := range []LeaseClock{NewLeaseClock(run, NewLeaseClock(nil, wall)), NewLeaseClock(nil, NewLeaseClock(run, wall))} {
		if got := clock.Now(); !got.Equal(leaseClockOpened.Add(time.Hour)) {
			t.Fatalf("read %v, not on the run's clock", got)
		}
	}
}

func TestRunClocksAreKeptForLiveRunsAndBrieflyForEndedRuns(t *testing.T) {
	ctx := context.Background()
	coordinator, err := NewCoordinator(NewMemoryRunJournal())
	if err != nil {
		t.Fatal(err)
	}
	openRun := func(id string) ReviewRunPlan {
		plan := clockStepPlanFor(t, id)
		if _, err := coordinator.Open(ctx, plan, leaseClockOpened); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	live := openRun("run-live")
	ended := openRun("run-ended")
	clock := coordinator.RunClock(ended.Scope())
	if _, err := coordinator.CancelRun(ctx, ended, leaseClockOpened.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if clock == nil || coordinator.RunClock(ended.Scope()) != clock {
		t.Fatal("an ended run's clock was dropped at once")
	}
	for i := range endedRunClocks {
		plan := openRun(fmt.Sprintf("run-%d", i))
		if _, err := coordinator.CancelRun(ctx, plan, leaseClockOpened.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if coordinator.RunClock(ended.Scope()) != nil {
		t.Fatal("an ended run's clock was kept past the bound")
	}
	if coordinator.RunClock(live.Scope()) == nil {
		t.Fatal("a live run's clock was removed")
	}
	// A clock handed out earlier keeps reading after the journal drops it.
	if got := clock.At(leaseClockOpened.Add(time.Minute)); !got.Equal(leaseClockOpened.Add(time.Minute)) {
		t.Fatalf("dropped clock reads %v", got)
	}
}

func TestRestartAfterForwardStepReplaysFileJournal(t *testing.T) {
	ctx := context.Background()
	steps := stepWallClock(t)
	root := filepath.Join(t.TempDir(), "journal")
	journal, err := NewFileRunJournal(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	plan := clockStepPlanFor(t, "run-file-forward-step")
	coordinator, lease := openClaimedRun(t, journal, plan)
	claimedAt := leaseClockOpened.Add(2 * time.Second)
	steps.step(2 * time.Hour)
	wall := claimedAt.Add(2*time.Hour + 10*time.Second)
	if _, _, err := coordinator.RenewTaskLease(ctx, plan, lease, wall); err != nil {
		t.Fatalf("renewal after step: %v", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewFileRunJournal(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted, err := NewCoordinator(reopened)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := restarted.Resume(ctx, plan.Scope()); err != nil {
		t.Fatalf("replay after restart: %v", err)
	}
	if restarted.RunClock(plan.Scope()) != nil {
		t.Fatal("a reopened journal has a clock for a run it has not moved")
	}
	// The restarted daemon records the run on the wall clock again, so the
	// lease granted before the restart is judged against it.
	state, err := restarted.Advance(ctx, plan, wall.Add(time.Second))
	runtime, _ := state.Task("source")
	if err != nil || runtime.Status() != TaskRuntimeFailed || !state.LastOccurredAt().Equal(wall.Add(time.Second)) {
		t.Fatalf("after restart status=%v recorded=%v err=%v", runtime.Status(), state.LastOccurredAt(), err)
	}
}

// After a restart behind a backward step, the run's clock starts at the run's
// last event and advances by elapsed time, so a lease granted before the
// restart still ends a lease duration later.
func TestRestartAfterBackwardStepStartsAtLastEvent(t *testing.T) {
	ctx := context.Background()
	steps := stepWallClock(t)
	root := filepath.Join(t.TempDir(), "journal")
	journal, err := NewFileRunJournal(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	plan := clockStepPlanFor(t, "run-file-backward-step")
	_, lease := openClaimedRun(t, journal, plan)
	claimedAt := leaseClockOpened.Add(2 * time.Second)
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileRunJournal(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted, err := NewCoordinator(reopened)
	if err != nil {
		t.Fatal(err)
	}

	steps.step(-time.Hour)
	back := claimedAt.Add(-time.Hour)
	renewed, _, err := restarted.RenewTaskLease(ctx, plan, lease, back)
	if err != nil || !renewed.ExpiresAt().Equal(lease.ExpiresAt()) {
		t.Fatalf("renewal after restart expires=%v err=%v", renewed.ExpiresAt(), err)
	}
	state, err := restarted.Advance(ctx, plan, back.Add(time.Minute+time.Second))
	runtime, _ := state.Task("source")
	if err != nil || runtime.Status() != TaskRuntimeFailed || !state.LastOccurredAt().Equal(claimedAt.Add(time.Minute+time.Second)) {
		t.Fatalf("a minute after restart status=%v recorded=%v err=%v", runtime.Status(), state.LastOccurredAt(), err)
	}
}

// A journal adds a clock only for an active run, so moving an ended run after
// a restart leaves no clock behind.
func TestStartAddsNoClockForAnEndedRun(t *testing.T) {
	ctx := context.Background()
	coordinator, err := NewCoordinator(NewMemoryRunJournal())
	if err != nil {
		t.Fatal(err)
	}
	live, ended := clockStepPlanFor(t, "run-start-live"), clockStepPlanFor(t, "run-start-ended")
	var states []ReviewRunState
	for _, plan := range []ReviewRunPlan{live, ended} {
		state, err := coordinator.Open(ctx, plan, leaseClockOpened)
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, state)
	}
	endedState, err := coordinator.CancelRun(ctx, ended, leaseClockOpened.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var clocks runClocks
	if clocks.start(endedState) != nil || clocks.get(ended.Scope()) != nil {
		t.Fatal("an ended run was given a clock")
	}
	if clocks.start(states[0]) == nil || clocks.get(live.Scope()) == nil {
		t.Fatal("an active run was given no clock")
	}
}

// A terminal event that is durable although its append reports a failure
// still moves the run's clock among the ended runs' clocks.
func TestAppendFailureAfterRenameStillEndsRunClock(t *testing.T) {
	ctx := context.Background()
	journal, err := NewFileRunJournal(filepath.Join(t.TempDir(), "journal"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	coordinator, err := NewCoordinator(journal)
	if err != nil {
		t.Fatal(err)
	}
	plan := clockStepPlanFor(t, "run-append-failure")
	if _, err := coordinator.Open(ctx, plan, leaseClockOpened); err != nil {
		t.Fatal(err)
	}
	clock := coordinator.RunClock(plan.Scope())
	journal.afterStreamRename = func(audit.ReviewScope) error { return errors.New("directory sync failed") }
	if _, err := coordinator.CancelRun(ctx, plan, leaseClockOpened.Add(time.Second)); err == nil {
		t.Fatal("the failed append was reported as done")
	}
	if head, _, err := journal.Head(ctx, plan.Scope()); err != nil || head.Kind() != RunEventCanceled {
		t.Fatalf("the cancellation is not durable: %v", err)
	}
	if clock == nil || len(journal.clocks.ended) != 1 || journal.clocks.ended[0].clock != clock {
		t.Fatal("the ended run's clock was not moved among the ended runs' clocks")
	}
}

func TestPacketPreparedAfterForwardStepReplays(t *testing.T) {
	ctx := context.Background()
	steps := stepWallClock(t)
	plan := packetStepPlan(t)
	coordinator, err := NewCoordinator(NewMemoryRunJournal())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.Open(ctx, plan, leaseClockOpened); err != nil {
		t.Fatal(err)
	}
	at := leaseClockOpened.Add(100 * time.Millisecond)
	for _, key := range []string{"source", "change", "analysis", "memory"} {
		task, _ := plan.Task(key)
		lease, ok, err := coordinator.ClaimTask(ctx, plan, key, task.HandlerIdentity(), "worker", at)
		if err != nil || !ok {
			t.Fatalf("claim %s: %v", key, err)
		}
		success, _ := NewTaskSuccess(strings.Repeat("e", 64))
		if _, err := coordinator.CompleteTask(ctx, plan, lease, success, at.Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		at = at.Add(20 * time.Millisecond)
	}
	task, _ := plan.Task("context")
	lease, ok, err := coordinator.ClaimTask(ctx, plan, "context", task.HandlerIdentity(), "worker", at)
	if err != nil || !ok {
		t.Fatalf("context lease: %v", err)
	}

	// The packet is made in lease time after the wall clock jumps two hours,
	// past its one-hour retention.
	steps.step(2 * time.Hour)
	created := at.Add(time.Second)
	packet, err := artifact.New(plan.Scope(), artifact.KindContextPacket, "application/json", artifact.ClassificationInternal, artifact.OriginHost, artifact.ProtectionProcessPrivate, []string{strings.Repeat("e", 64)}, []byte(`{"packet":"after a step"}`), created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	descriptor := ContextPacketDescriptor{
		ArtifactIdentity: packet.Identity(), LeaseIdentity: lease.Identity(), LeaseEventIdentity: lease.EventIdentity(), PayloadDigest: packet.PayloadDigest(), Classification: packet.Classification().String(), Protection: packet.Protection().String(),
		Provenance: packet.Provenance(), SourceRootIdentity: strings.Repeat("a", 64), SnapshotIdentity: strings.Repeat("b", 64), DependencyIdentities: []string{strings.Repeat("e", 64)},
		CreatedAtMilliseconds: packet.CreatedAt().UnixMilli(), ExpiresAtMilliseconds: packet.ExpiresAt().UnixMilli(),
	}
	prepared, err := coordinator.PrepareContextPacket(ctx, plan, lease, descriptor, created.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("prepare after step: %v", err)
	}
	if !prepared.event.OccurredAt().Equal(created) {
		t.Fatalf("prepared at %v, want %v", prepared.event.OccurredAt(), created)
	}
	_, state, err := coordinator.Resume(ctx, plan.Scope())
	if err != nil {
		t.Fatalf("replay after step: %v", err)
	}
	if runtime, _ := state.Task("context"); runtime.preparedEventIdentity != prepared.Identity() {
		t.Fatal("the prepared packet was not replayed")
	}
}

func packetStepPlan(t *testing.T) ReviewRunPlan {
	t.Helper()
	tasks := []struct {
		key          string
		kind         TaskKind
		dependencies []string
	}{
		{"source", TaskAcquireSource, nil}, {"change", TaskBuildChange, []string{"source"}},
		{"analysis", TaskInspectDeterministic, []string{"change"}}, {"memory", TaskRetrieveContext, []string{"change"}},
		{"context", TaskAssembleContext, []string{"analysis", "memory"}},
		{"candidates", TaskGenerateCandidates, []string{"context"}}, {"verification", TaskVerifyCandidates, []string{"candidates"}},
		{"readiness", TaskEvaluatePublication, []string{"verification"}}, {"publication", TaskPublishResult, []string{"readiness"}},
	}
	definitions := make([]TaskDefinition, 0, len(tasks))
	for _, task := range tasks {
		maxAttempts := uint8(3)
		if task.key == "publication" {
			maxAttempts = 1
		}
		definition, err := NewTaskDefinition(task.key, task.kind, strings.Repeat("a", 64), strings.Repeat("d", 64), task.dependencies, maxAttempts, 1000, 30000, true)
		if err != nil {
			t.Fatal(err)
		}
		definitions = append(definitions, definition)
	}
	scope := clockStepPlanFor(t, "run-packet-step").Scope()
	plan, err := NewReviewRunPlan(scope, strings.Repeat("b", 64), strings.Repeat("c", 64), ReviewRunRequired, definitions)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestReceiptClockMeasuresLeaseFromReceipt(t *testing.T) {
	plan := clockStepPlanFor(t, "run-receipt")
	_, lease := openClaimedRun(t, NewMemoryRunJournal(), plan)
	issued := leaseClockOpened.Add(2 * time.Second)
	// A worker clock an hour ahead of the server's, and one an hour behind.
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		received := issued.Add(skew)
		clock := NewReceiptClock(plan, lease, received)
		for _, check := range []struct{ wall, want time.Time }{
			{received, issued},
			{received.Add(30 * time.Second), issued.Add(30 * time.Second)},
			{received.Add(time.Minute), lease.ExpiresAt()},
		} {
			if got := clock.At(check.wall); !got.Equal(check.want) {
				t.Fatalf("skew %v: lease time at %v=%v want %v", skew, check.wall, got, check.want)
			}
		}
	}
}
