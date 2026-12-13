package syntaxwasm

import (
	"testing"

	"golang.org/x/sys/unix"
)

// cpuWork is the CPU time in nanoseconds that the calling thread has used.
// Unlike wall-clock time it does not grow while the thread waits for a CPU
// on a loaded machine, and other threads' work does not count.
func cpuWork(t testing.TB) uint64 {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &now); err != nil {
		t.Fatal(err)
	}
	return uint64(now.Nano())
}
