package search

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// FillPacing is the share of its own time that a background fill spends in batches, and the cluster
// write-ahead log rate that it paces to.
type FillPacing struct {
	Duty              float64
	WALBytesPerSecond int64
}

func (p FillPacing) Pause(elapsed time.Duration, walBytes int64) time.Duration {
	dutyWait := float64(elapsed) * (1/p.Duty - 1)
	walWait := float64(walBytes)/float64(p.WALBytesPerSecond)*float64(time.Second) - float64(elapsed)
	wait := max(dutyWait, walWait, 0)
	if wait >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(wait)
}

type FillLoop struct {
	Fill                                 func(context.Context) (int64, error) `json:"-" dispatch:"private"`
	Done                                 func(context.Context) (bool, error)  `json:"-" dispatch:"private"`
	Again                                bool                                 `json:"-" dispatch:"private"`
	Gone                                 error                                `json:"-" dispatch:"private"`
	Table                                string                               `json:"-" dispatch:"private"`
	ExpectedRetry                        error                                `json:"-" dispatch:"private"`
	FailedLine, DoneFailedLine, GoneLine string                               `json:"-" dispatch:"private"`
}

func RunLeasedFill(ctx context.Context, c clock.Clock, leases duty.Leases, lease string, retry time.Duration, fill FillLoop) {
	for {
		finished, gone := TryLeasedFill(ctx, leases, lease, fill)
		if gone || finished && !fill.Again || ctx.Err() != nil {
			return
		}
		if !fill.waitUntilOwed(ctx, c, retry) {
			return
		}
	}
}

func (fill FillLoop) waitUntilOwed(ctx context.Context, c clock.Clock, retry time.Duration) bool {
	for {
		if c.Sleep(ctx, duty.Jittered(retry)) != nil {
			return false
		}
		owed, gone := fill.Owed(ctx)
		if owed || gone || !fill.Again || ctx.Err() != nil {
			return owed
		}
	}
}

func TryLeasedFill(ctx context.Context, leases duty.Leases, lease string, fill FillLoop) (finished, gone bool) {
	duty.Exclusive(ctx, nil, leases, lease, time.Time{}, 0, func(ctx context.Context) {
		rows, err := fill.Fill(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if gone = fill.ProgressRowGone(err); gone {
				return
			}
			if !errors.Is(err, fill.ExpectedRetry) {
				slog.Error(fill.FailedLine, "error", err, "rows", rows)
			}
			return
		}
		finished = true
	})
	return finished, gone
}

func (fill FillLoop) Owed(ctx context.Context) (owed, gone bool) {
	done, err := fill.Done(ctx)
	switch {
	case err == nil:
		return !done, false
	case ctx.Err() != nil:
		return false, false
	case fill.ProgressRowGone(err):
		return false, true
	}
	slog.Error(fill.DoneFailedLine, "error", err)
	return true, false
}

func (fill FillLoop) ProgressRowGone(err error) bool {
	if !errors.Is(err, fill.Gone) {
		return false
	}
	slog.Error(fill.GoneLine, "error", err, "progress_table", fill.Table)
	return true
}

// FillMinDuty is the smallest Duty that a setting may give a fill.
const FillMinDuty = 0.001

func KeyFillWait(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
	return FillPacing{Duty: share, WALBytesPerSecond: walBytesPerSecond}.Pause(elapsed, walBytes)
}
