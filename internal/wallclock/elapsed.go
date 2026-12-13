package wallclock

import (
	"sync/atomic"
	"testing"
	"time"
)

var elapsed atomic.Pointer[func(time.Time) time.Duration]

func init() {
	source := systemElapsed
	if testing.Testing() {
		source = wallElapsed
	}
	elapsed.Store(&source)
}

// Elapsed reads a clock that wall-clock steps do not move: the unbiased
// interrupt time on Windows, and Go's monotonic clock elsewhere, which on
// Linux is CLOCK_MONOTONIC. On Linux and Windows it stops while the machine
// sleeps. at is the caller's wall reading, which the system clock ignores.
// Test binaries measure by at instead, so tests that drive a fixed clock stay
// deterministic.
func Elapsed(at time.Time) time.Duration { return (*elapsed.Load())(at) }

// SetElapsedSource makes source answer Elapsed until restore is called.
// Tests use it to step the wall clock away from elapsed time.
func SetElapsedSource(source func(at time.Time) time.Duration) (restore func()) {
	previous := elapsed.Swap(&source)
	return func() { elapsed.Store(previous) }
}

func wallElapsed(at time.Time) time.Duration { return time.Duration(at.UnixNano()) }
