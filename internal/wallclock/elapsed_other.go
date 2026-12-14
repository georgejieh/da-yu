//go:build !windows

package wallclock

import "time"

var started = time.Now()

// systemElapsed reads Go's monotonic clock. On Linux that is CLOCK_MONOTONIC,
// which stops while the machine is suspended.
func systemElapsed(time.Time) time.Duration { return time.Since(started) }
