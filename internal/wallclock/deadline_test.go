package wallclock

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A deadline context lives while elapsed time stands still, however much wall
// time passes, keeps the deadline it reports, and ends as soon as elapsed time
// passes its deadline; contexts made from it end with it.
func TestDeadlineContextEndsOnElapsedTime(t *testing.T) {
	var elapsed atomic.Int64
	t.Cleanup(SetElapsedSource(func(time.Time) time.Duration { return time.Duration(elapsed.Load()) }))
	ctx, cancel := WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	child, stop := context.WithCancel(ctx)
	defer stop()
	estimate, _ := ctx.Deadline()
	time.Sleep(100 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatalf("ended while no elapsed time passed: %v", ctx.Err())
	}
	if again, _ := ctx.Deadline(); !again.Equal(estimate) {
		t.Fatalf("deadline moved from %v to %v", estimate, again)
	}
	elapsed.Store(int64(20 * time.Millisecond))
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("not ended at once: %v", ctx.Err())
	}
	for _, c := range []context.Context{ctx, child} {
		select {
		case <-c.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("did not end once its time had elapsed")
		}
		if !errors.Is(c.Err(), context.DeadlineExceeded) {
			t.Fatalf("err=%v", c.Err())
		}
	}
}

// A deadline context ends as soon as its parent ends or it is canceled.
func TestDeadlineContextEndsWithItsParentOrCancel(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := WithTimeout(parent, time.Hour)
	defer cancel()
	cancelParent()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("not ended with its parent at once: %v", ctx.Err())
	}
	<-ctx.Done()
	ctx, cancel = WithTimeout(context.Background(), time.Hour)
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("err=%v", ctx.Err())
	}
	ctx, cancel = WithDeadline(context.Background(), DeadlineAfter(-time.Second))
	defer cancel()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("a passed deadline did not end it: %v", ctx.Err())
	}
}
