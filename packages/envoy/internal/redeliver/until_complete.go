package redeliver

import (
	"context"
	"errors"
	"slices"
	"time"
)

const leaseRetry = 5 * time.Second

// RunUntilComplete runs the listener's passes until one completes with no live claim. It
// keeps the hook's lease between passes and releases it on completion or cancellation, after
// BeforeLeaseYield (stopHolding). While it waits between passes, it forwards again each App
// limit a pass could neither store nor forward, as the running loop does (awaitNextPass).
func (s *Sweeper) RunUntilComplete(ctx context.Context, interval time.Duration) error {
	if s.Holder == "" {
		return errors.New("continuous webhook redelivery needs a lease holder")
	}
	defer s.stopHolding(ctx)
	for ctx.Err() == nil {
		report, err := s.sweepAndReport(ctx, true)
		wait := jittered(interval)
		switch {
		case err == nil && report.Complete:
			running, err := s.claimRuns()
			if err == nil && !running && ctx.Err() == nil {
				return nil
			}
			s.Logger.Info("webhook redelivery makes one more pass, since a claim may still run", append(s.hookAttrs(), "error", err)...)
		case report.Standby || report.LeaseLost:
			wait = leaseRetry
		case err == nil && report.Capped && !report.Gated:
			continue
		}
		if !s.awaitNextPass(ctx, s.clock(), wait) {
			return ctx.Err()
		}
	}
	return ctx.Err()
}

func (s *Sweeper) claimRuns() (bool, error) {
	now := s.now()
	open, _, err := s.openDue(now, now.Add(claimDeadline()), true)
	return slices.ContainsFunc(open, func(stored openRecord) bool {
		return stored.record.InFlight && now.Before(stored.record.claimEndsAt())
	}), err
}
