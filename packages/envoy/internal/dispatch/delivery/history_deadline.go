package delivery

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// HistoryStop describes a history read stopped by its history deadline.
// Calls counts page attempts; GitHubWait excludes slot and retry waits.
type HistoryStop struct {
	Repo       string
	Number     int
	Head       string
	Calls      int
	PagesLeft  int
	GitHubWait time.Duration
}

type historyDeadlineKey struct{}
type historyDeadline struct {
	stop   context.Context
	report func(HistoryStop)
}

// WithHistoryDeadline bounds history reads alone by stop, without ending ctx or its database work.
func WithHistoryDeadline(ctx, stop context.Context, report func(HistoryStop)) context.Context {
	return context.WithValue(ctx, historyDeadlineKey{}, &historyDeadline{stop: stop, report: report})
}

type historyMeterKey struct{}
type historyMeter struct {
	waited atomic.Int64
	calls  atomic.Int64
}

func historyMeterOf(ctx context.Context) *historyMeter {
	meter, _ := ctx.Value(historyMeterKey{}).(*historyMeter)
	return meter
}

func (m *historyMeter) add(spent time.Duration) {
	if m != nil {
		m.waited.Add(int64(spent))
		m.calls.Add(1)
	}
}

type historyStoppedError struct {
	stop  HistoryStop
	cause error
}

func (e *historyStoppedError) Error() string {
	return fmt.Sprintf("the history read of %s PR #%d stopped at its deadline after %d page attempts: %v", e.stop.Repo, e.stop.Number, e.stop.Calls, e.cause)
}
func (e *historyStoppedError) Unwrap() error { return e.cause }

func boundHistoryRead(ctx context.Context, repo string, number int, head string) (context.Context, func(error) error) {
	deadline, _ := ctx.Value(historyDeadlineKey{}).(*historyDeadline)
	if deadline == nil {
		return ctx, func(err error) error { return err }
	}
	meter := &historyMeter{}
	bounded, cancel := context.WithCancelCause(context.WithValue(ctx, historyMeterKey{}, meter))
	if deadline.stop.Err() != nil {
		cancel(context.Cause(deadline.stop))
	}
	unhook := context.AfterFunc(deadline.stop, func() { cancel(context.Cause(deadline.stop)) })
	return bounded, func(err error) error {
		unhook()
		cancel(context.Canceled)
		if err == nil || ctx.Err() != nil || deadline.stop.Err() == nil ||
			!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Cause(deadline.stop)) {
			return err
		}
		stopped := HistoryStop{Repo: repo, Number: number, Head: head, Calls: int(meter.calls.Load()), PagesLeft: -1, GitHubWait: time.Duration(meter.waited.Load())}
		if deadline.report != nil {
			deadline.report(stopped)
		}
		return &historyStoppedError{stop: stopped, cause: context.Cause(deadline.stop)}
	}
}

func historyWasStopped(err error) bool {
	var stopped *historyStoppedError
	return errors.As(err, &stopped)
}
