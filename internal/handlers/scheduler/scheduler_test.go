package scheduler_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-backup/internal/handlers/scheduler"
)

type every struct{}

func (every) Next(t time.Time) time.Time { return t.Add(time.Minute) }

type recorder struct {
	mu      sync.Mutex
	reasons []string
	seen    chan string
}

func newRecorder() *recorder { return &recorder{seen: make(chan string, 16)} }

func (r *recorder) skipped(_ context.Context, reason string) {
	r.mu.Lock()
	r.reasons = append(r.reasons, reason)
	r.mu.Unlock()
	r.seen <- reason
}

func (r *recorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reasons...)
}

func wait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
		var zero T
		return zero
	}
}

var fixed = func() time.Time { return time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC) }

// P2U10: a tick while a run is active is skipped.
func TestP2U10_BusyTick(t *testing.T) {
	ticks := make(chan time.Time)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	rec := newRecorder()
	s := &scheduler.Scheduler{
		Schedule: every{}, LockedCode: 4, Skipped: rec.skipped, StopTimeout: time.Second,
		Now:   fixed,
		After: func(time.Duration) <-chan time.Time { return ticks },
		Job: func(context.Context) int {
			started <- struct{}{}
			<-release
			return 0
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, false); close(done) }()

	ticks <- time.Now()
	wait(t, started)
	ticks <- time.Now()
	if got := wait(t, rec.seen); got != scheduler.SkipBusy {
		t.Fatalf("reason %q", got)
	}
	select {
	case <-started:
		t.Fatal("a second run started")
	default:
	}
	close(release)
	cancel()
	wait(t, done)
	if got := rec.list(); len(got) != 1 {
		t.Fatalf("skipped %v", got)
	}
}

// P2U10: the scheduler continues after each exit code. Exit code 4 is a skipped
// run.
func TestP2U10_ExitCodes(t *testing.T) {
	ticks := make(chan time.Time)
	codes := []int{1, 3, 4, 0}
	ran := make(chan int, 8)
	rec := newRecorder()
	next := 0
	s := &scheduler.Scheduler{
		Schedule: every{}, LockedCode: 4, Skipped: rec.skipped, StopTimeout: time.Second,
		Now:   fixed,
		After: func(time.Duration) <-chan time.Time { return ticks },
		Job: func(context.Context) int {
			c := codes[next]
			next++
			ran <- c
			return c
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, false); close(done) }()
	for _, want := range codes {
		ticks <- time.Now()
		if got := wait(t, ran); got != want {
			t.Fatalf("run gave %d, want %d", got, want)
		}
		if want == 4 {
			if got := wait(t, rec.seen); got != scheduler.SkipLocked {
				t.Fatalf("reason %q", got)
			}
		}
	}
	cancel()
	wait(t, done)
	if got := rec.list(); len(got) != 1 || got[0] != scheduler.SkipLocked {
		t.Fatalf("skipped %v", got)
	}
}

// P2U10: --run-now starts a run before the first time.
func TestP2U10_RunNow(t *testing.T) {
	ran := make(chan struct{}, 2)
	s := &scheduler.Scheduler{
		Schedule: every{}, LockedCode: 4, StopTimeout: time.Second,
		Job: func(context.Context) int { ran <- struct{}{}; return 0 },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, true); close(done) }()
	wait(t, ran)
	cancel()
	wait(t, done)
}

// P2U11: SIGTERM during a run. The run gets the stop time, and then the
// scheduler cancels its context.
func TestP2U11_StopTimeout(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan time.Duration, 1)
	s := &scheduler.Scheduler{
		Schedule: every{}, LockedCode: 4, StopTimeout: time.Second,
		Job: func(ctx context.Context) int {
			close(started)
			begin := time.Now()
			<-ctx.Done()
			cancelled <- time.Since(begin)
			return 1
		},
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, true); close(done) }()
	wait(t, started)
	stop()
	d := wait(t, cancelled)
	if d < 900*time.Millisecond || d > 4*time.Second {
		t.Fatalf("the run was cancelled after %v", d)
	}
	wait(t, done)
}

// A run that ends before the stop time is not cancelled.
func TestStopWaitsForRun(t *testing.T) {
	started := make(chan struct{})
	finish := make(chan struct{})
	var mu sync.Mutex
	cancelledEarly := false
	s := &scheduler.Scheduler{
		Schedule: every{}, LockedCode: 4, StopTimeout: 30 * time.Second,
		Job: func(ctx context.Context) int {
			close(started)
			select {
			case <-finish:
			case <-ctx.Done():
				mu.Lock()
				cancelledEarly = true
				mu.Unlock()
			}
			return 0
		},
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx, true); close(done) }()
	wait(t, started)
	stop()
	time.Sleep(50 * time.Millisecond)
	close(finish)
	wait(t, done)
	mu.Lock()
	defer mu.Unlock()
	if cancelledEarly {
		t.Fatal("the run was cancelled before the stop time")
	}
}
