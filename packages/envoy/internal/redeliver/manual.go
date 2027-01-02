package redeliver

import (
	"context"
	"errors"
	"time"
)

const sinceProgressKey = "since"

// WouldRedeliver reports a due request in a dry run.
const WouldRedeliver Outcome = "would-redeliver"

// SweepSince lists all attempts in an operator's time window and considers the
// hook's open records. It keeps manual listing progress under its own key.
// A dry run may configure the bucket and record an App rate limit GitHub answered for Dispatch;
// it saves no backoff and no strike of the sweep's own (strike).
func (s *Sweeper) SweepSince(ctx context.Context, since time.Duration, dryRun bool) (Report, error) {
	if err := s.openState(ctx); err != nil {
		return Report{}, err
	}
	run := s.newRun(withDryRun(ctx, dryRun))
	run.manual, run.dryRun = true, dryRun
	head := segment{head: true, bound: run.now.Add(-since)}
	run.report.Since = head.bound
	held, err := s.readProgress(sinceProgressKey)
	if err != nil {
		return run.report, err
	}
	run.resume(held)
	for _, owed := range run.owed {
		run.report.Since = earliest(run.report.Since, later(owed.Bound, run.now.Add(-retention)))
	}
	var startHold hold
	var holdRevision uint64
	if !dryRun {
		startHold, holdRevision, err = s.readHold()
		if err != nil {
			return run.report, err
		}
	}
	open, err := s.scanOpenRecords()
	if err != nil {
		run.report.Complete = false
		run.keepManualProgress(head)
		return run.report, err
	}
	run.due = make(map[string]bool, len(open))
	for _, pending := range open {
		run.due[pending.guid] = true
	}
	run.awaiting = run.awaited(open)
	limited, listErr := run.read(head)
	if !limited && listErr == nil && ctx.Err() == nil {
		limited, listErr = run.readOwed()
	}
	if err := ctx.Err(); limited || err != nil {
		run.report.Complete = false
		run.keepManualProgress(head)
		return run.report, errors.Join(listErr, err)
	}
	if listErr != nil {
		run.report.Complete = false
	}
	limited, err = run.requestDue(open)
	if err == nil && listErr == nil {
		run.finish()
	}
	if limited || err != nil || listErr != nil {
		run.report.Complete = false
		run.keepManualProgress(head)
		return run.report, errors.Join(listErr, err)
	}
	if holdRevision != 0 {
		s.clearHold(ctx, startHold)
	}
	if run.progress.At.Equal(run.now) && len(run.owed) == 0 {
		run.dropProgress()
	} else {
		run.keepManualProgress(head)
	}
	return run.report, nil
}

func (r *sweepRun) keepManualProgress(head segment) {
	if r.dryRun {
		return
	}
	if !r.progress.At.Equal(r.now) {
		r.progress.At = r.now
		r.progress.Owed = keepOwed(append([]stretch{head.owedFrom("")}, r.owed...))
	}
	r.keepProgress()
}

type dryRunKey struct{}

// withDryRun marks ctx as a dry run's, whose strikes write no hold (strike).
func withDryRun(ctx context.Context, dryRun bool) context.Context {
	if !dryRun {
		return ctx
	}
	return context.WithValue(ctx, dryRunKey{}, true)
}

func isDryRun(ctx context.Context) bool {
	dryRun, _ := ctx.Value(dryRunKey{}).(bool)
	return dryRun
}
