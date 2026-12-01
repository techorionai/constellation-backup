// Package scheduler is the cron loop of the command schedule (decision D9 of
// plan 002).
package scheduler

import (
	"context"
	"log/slog"
	"time"
)

// Schedule gives the next time of a run. The type Schedule of
// github.com/robfig/cron/v3 has this method.
type Schedule interface {
	Next(t time.Time) time.Time
}

// Run reasons for a skipped run.
const (
	// SkipBusy is a time that came while the previous run was active.
	SkipBusy = "busy"
	// SkipLocked is a run that found the lock of another container.
	SkipLocked = "locked"
)

// Scheduler runs a job at the times of a schedule.
type Scheduler struct {
	Schedule Schedule
	// Job runs one backup and returns its exit code.
	Job func(ctx context.Context) int
	// LockedCode is the exit code of a run that did not start because another
	// container holds the lock. The scheduler counts it as a skipped run.
	LockedCode int
	// Skipped is called for each skipped run. It can be nil.
	Skipped func(ctx context.Context, reason string)
	// StopTimeout is the time that the scheduler waits for an active run
	// after the context ends.
	StopTimeout time.Duration
	Logger      *slog.Logger
	// Now and After are for the tests. The defaults are time.Now and the
	// function that waits with a timer.
	Now   func() time.Time
	After func(d time.Duration) <-chan time.Time
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) after(d time.Duration) <-chan time.Time {
	if s.After != nil {
		return s.After(d)
	}
	return time.After(d)
}

func (s *Scheduler) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s *Scheduler) skip(ctx context.Context, reason string) {
	if s.Skipped != nil {
		s.Skipped(ctx, reason)
	}
}

// Run starts the loop and returns when ctx ends and the active run, if any,
// is over. It starts a run at once if runNow is true. A run does not stop when
// ctx ends. The scheduler waits for it up to StopTimeout and then cancels it.
func (s *Scheduler) Run(ctx context.Context, runNow bool) {
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRun()

	results := make(chan int, 1)
	active := false
	start := func() {
		active = true
		go func() { results <- s.Job(runCtx) }()
	}
	if runNow {
		s.log().Info("scheduled run starts", "reason", "run-now")
		start()
	}

	next := s.Schedule.Next(s.now())
	s.log().Info("schedule started", "next", next.UTC().Format(time.RFC3339))
	tick := s.after(next.Sub(s.now()))
	for {
		select {
		case <-ctx.Done():
			s.drain(active, results, cancelRun)
			return
		case code := <-results:
			active = false
			s.log().Info("scheduled run ended", "exit_code", code)
			if code == s.LockedCode {
				s.skip(ctx, SkipLocked)
			}
		case <-tick:
			if active {
				s.log().Warn("scheduled run skipped, the previous run is active")
				s.skip(ctx, SkipBusy)
			} else {
				s.log().Info("scheduled run starts", "reason", "schedule")
				start()
			}
			next = s.Schedule.Next(s.now())
			tick = s.after(next.Sub(s.now()))
		}
	}
}

// drain waits for the active run up to StopTimeout and then cancels it.
func (s *Scheduler) drain(active bool, results <-chan int, cancelRun context.CancelFunc) {
	if !active {
		return
	}
	s.log().Info("stop requested, the scheduler waits for the active run", "timeout", s.StopTimeout.String())
	select {
	case code := <-results:
		s.log().Info("scheduled run ended", "exit_code", code)
		return
	case <-s.after(s.StopTimeout):
	}
	s.log().Warn("stop timeout, the scheduler cancels the active run")
	cancelRun()
	code := <-results
	s.log().Info("scheduled run ended", "exit_code", code)
}
