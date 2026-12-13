package wallclock

import (
	"context"
	"sync"
	"time"
)

// Deadline is a point on the Elapsed clock, so a wall-clock step does not
// bring it closer, and on Linux and Windows neither does time asleep.
type Deadline time.Duration

// DeadlineAfter returns the deadline span from now.
func DeadlineAfter(span time.Duration) Deadline { return Deadline(Elapsed(time.Now()) + span) }

// Left returns the elapsed time left before d.
func (d Deadline) Left() time.Duration { return time.Duration(d) - Elapsed(time.Now()) }

// WithTimeout returns a copy of parent that ends span of elapsed time from
// now, with context.DeadlineExceeded as its error.
func WithTimeout(parent context.Context, span time.Duration) (context.Context, context.CancelFunc) {
	return WithDeadline(parent, DeadlineAfter(span))
}

// WithDeadline returns a copy of parent that ends once d passes, with
// context.DeadlineExceeded as its error. It checks d whenever the time left
// would have run out on Go's timers, which on Windows count time asleep.
func WithDeadline(parent context.Context, d Deadline) (context.Context, context.CancelFunc) {
	c := &deadlineContext{Context: parent, deadline: d, done: make(chan struct{})}
	cancel := func() { c.end(context.Canceled) }
	if err := parent.Err(); err != nil {
		c.end(err)
		return c, cancel
	}
	left := d.Left()
	if left <= 0 {
		c.end(context.DeadlineExceeded)
		return c, cancel
	}
	go func() {
		timer := time.NewTimer(left)
		defer timer.Stop()
		for {
			select {
			case <-parent.Done():
				c.end(parent.Err())
				return
			case <-c.done:
				return
			case <-timer.C:
				if left := d.Left(); left > 0 {
					timer.Reset(left)
					continue
				}
				c.end(context.DeadlineExceeded)
				return
			}
		}
	}()
	return c, cancel
}

type deadlineContext struct {
	context.Context
	deadline Deadline
	done     chan struct{}
	mu       sync.Mutex
	err      error
}

// Deadline is the earlier of the parent's deadline and the wall-clock time at
// which the deadline passes if the wall clock keeps pace with elapsed time.
func (c *deadlineContext) Deadline() (time.Time, bool) {
	at := time.Now().Add(c.deadline.Left())
	if parent, ok := c.Context.Deadline(); ok && parent.Before(at) {
		return parent, true
	}
	return at, true
}

func (c *deadlineContext) Done() <-chan struct{} { return c.done }

// Err also reads the parent and the deadline, so it reports an end at once,
// before the goroutine watching them has run.
func (c *deadlineContext) Err() error {
	if err := c.Context.Err(); err != nil {
		c.end(err)
	} else if c.deadline.Left() <= 0 {
		c.end(context.DeadlineExceeded)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *deadlineContext) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
}
