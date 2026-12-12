package syntaxwasm

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var queryThreadCycleTime = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryThreadCycleTime")

// cpuWork is the CPU cycles that the calling thread has used. Unlike
// wall-clock time it does not grow while the thread waits for a CPU on a
// loaded machine, other threads' work does not count, and unlike
// GetThreadTimes it is not counted in clock ticks.
func cpuWork(t testing.TB) uint64 {
	var cycles uint64
	if ok, _, err := queryThreadCycleTime.Call(uintptr(windows.CurrentThread()), uintptr(unsafe.Pointer(&cycles))); ok == 0 {
		t.Fatal(err)
	}
	return cycles
}
