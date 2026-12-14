//go:build windows

package wallclock

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var queryUnbiasedInterruptTime = windows.NewLazySystemDLL("kernel32.dll").NewProc("QueryUnbiasedInterruptTime")

// systemElapsed reads the unbiased interrupt time, which leaves out time
// spent asleep or hibernating. Go's monotonic clock on Windows counts it.
func systemElapsed(time.Time) time.Duration {
	var ticks uint64 // 100-nanosecond intervals
	if ok, _, err := queryUnbiasedInterruptTime.Call(uintptr(unsafe.Pointer(&ticks))); ok == 0 {
		panic("wallclock: QueryUnbiasedInterruptTime: " + err.Error())
	}
	return time.Duration(ticks) * 100
}
