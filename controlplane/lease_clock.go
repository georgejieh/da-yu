package controlplane

import (
	"slices"
	"sync"
	"time"

	"github.com/georgejieh/da-yu/audit"
	"github.com/georgejieh/da-yu/internal/wallclock"
)

// Lease time is the time a run records its events and judges its leases by.
// It starts on the wall clock when the run opens, or when a journal first
// moves the run after a restart, and from then on advances by elapsed time
// only, so a wall-clock step neither expires nor extends a lease. After a
// forward step the run's recorded times trail the wall clock by the step.
// A worker that receives a lease from another process measures it from
// receipt.

// RunClock reads one run's lease time. A reading records nothing, so a
// refused transition leaves lease time where it was. Readings stay at or after
// the run's last event as of the latest transition. A nil clock reads the wall
// clock.
type RunClock struct {
	mu    sync.Mutex
	base  time.Time     // lease time when mark was read; zero until the first reading
	mark  time.Duration // wallclock.Elapsed at base
	floor time.Time     // readings stay at or after it
}

func newRunClock(base, at time.Time) *RunClock {
	return &RunClock{base: base, mark: wallclock.Elapsed(at), floor: base}
}

// NewReceiptClock measures lease, received at wall time at from a process
// that coordinates the run, as if it were issued on receipt.
func NewReceiptClock(plan ReviewRunPlan, lease TaskLease, at time.Time) *RunClock {
	task, ok := plan.Task(lease.TaskKey())
	if !ok || lease.ExpiresAt().IsZero() {
		return newRunClock(at, at)
	}
	return newRunClock(lease.ExpiresAt().Add(-time.Duration(task.LeaseDurationMilliseconds())*time.Millisecond), at)
}

// At reads lease time for a caller whose wall clock reads at. A clock that
// has not been read yet starts on at, or on the run's last event if at is
// before it.
func (c *RunClock) At(at time.Time) time.Time {
	if c == nil {
		return at
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elapsed := wallclock.Elapsed(at)
	if c.base.IsZero() {
		c.base, c.mark = at, elapsed
		if c.floor.After(at) {
			c.base = c.floor
		}
	}
	if now := c.base.Add(elapsed - c.mark); now.After(c.floor) {
		return now
	}
	return c.floor
}

// hold keeps later readings at or after t.
func (c *RunClock) hold(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.After(c.floor) {
		c.floor = t
	}
}

// LeaseClock reads a wall clock on a run's lease clock.
type LeaseClock struct {
	run  *RunClock
	wall interface{ Now() time.Time }
}

// NewLeaseClock reads wall on run. A wall that is already a LeaseClock is
// read on run instead, or kept as it is when run is nil.
func NewLeaseClock(run *RunClock, wall interface{ Now() time.Time }) LeaseClock {
	if clock, ok := wall.(LeaseClock); ok {
		if run == nil {
			return clock
		}
		wall = clock.wall
	}
	return LeaseClock{run: run, wall: wall}
}

func (c LeaseClock) Now() time.Time { return c.run.At(c.wall.Now()) }

// endedRunClocks is how many ended runs keep their lease clocks, so their
// artifacts are read back on the times they were stamped with.
const endedRunClocks = 64

// runClocks holds the lease clocks of one journal's runs. A clock is added
// when a run opens or first moves. When the run ends it is kept among the
// latest ended runs' clocks, then removed; holders of a removed clock can keep
// reading it. Active runs' clocks are never removed.
type runClocks struct {
	mu    sync.Mutex
	runs  map[string]*RunClock
	ended []endedRunClock
}

type endedRunClock struct {
	scope string
	clock *RunClock
}

// runClockJournal is a journal that keeps its runs' lease clocks.
type runClockJournal interface{ runClocks() *runClocks }

func journalRunClocks(journal RunJournal) *runClocks {
	if j, ok := journal.(runClockJournal); ok {
		return j.runClocks()
	}
	return nil
}

func (t *runClocks) get(scope audit.ReviewScope) *RunClock {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.runs[scope.Identity()]
}

// start returns the clock of state's run, held at or after the run's latest
// event. An active run without one gets a clock that starts on its first
// reading; an ended run gets only the clock it still has.
func (t *runClocks) start(state ReviewRunState) *RunClock {
	if t == nil {
		return nil
	}
	scope := state.Plan().Scope().Identity()
	t.mu.Lock()
	clock, ok := t.runs[scope]
	if !ok && state.Status() == ReviewRunActive {
		clock = &RunClock{}
		if t.runs == nil {
			t.runs = map[string]*RunClock{}
		}
		t.runs[scope] = clock
	}
	t.mu.Unlock()
	if clock != nil {
		clock.hold(state.LastOccurredAt())
	}
	return clock
}

// appended starts a clock when a run opens and drops it when the run ends.
func (t *runClocks) appended(event RunEvent) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch event.Kind() {
	case RunEventOpened:
		if t.runs == nil {
			t.runs = map[string]*RunClock{}
		}
		t.runs[event.Scope().Identity()] = newRunClock(event.OccurredAt(), event.OccurredAt())
	case RunEventSucceeded, RunEventFailed, RunEventCanceled:
		scope := event.Scope().Identity()
		clock, ok := t.runs[scope]
		if !ok {
			return
		}
		t.ended = append(t.ended, endedRunClock{scope, clock})
		if len(t.ended) > endedRunClocks {
			if oldest := t.ended[0]; t.runs[oldest.scope] == oldest.clock {
				delete(t.runs, oldest.scope)
			}
			t.ended = slices.Delete(t.ended, 0, 1)
		}
	}
}
