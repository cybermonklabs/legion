package redeliver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const leaseRetry = 5 * time.Second

var errLeaseLost = errors.New("the connection that holds the redelivery lease is gone")

type watchedLease struct {
	duty.Leases
	conn *pgxpool.Conn
}

func (l *watchedLease) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := l.Leases.Acquire(ctx)
	l.conn = conn
	return conn, err
}

// RunUntilComplete makes the passes Run makes, one after the other, until one is complete and no
// claim runs, and answers nil then, or ctx's error where ctx ends first. A pass does not see the
// delivery of a claim that a killed process left behind until the claim ends. It holds the lease
// Run's passes take from its first pass to its last, also between them, so no server sweeps
// meanwhile. While another process holds the lease it tries for it again every few seconds. Where
// the lease's connection is lost it asks GitHub nothing until it holds the lease again.
func (s *Sweeper) RunUntilComplete(ctx context.Context, leases duty.Leases) error {
	lease := &watchedLease{Leases: leases}
	for {
		complete := false
		duty.Exclusive(ctx, s.Logger, lease, webhookRedeliveryLease, time.Time{}, 0, func(ctx context.Context) {
			s.leaseHeld = func() error {
				ctx, cancel := duty.LeaseCall()
				defer cancel()
				if err := lease.conn.Ping(ctx); err != nil {
					return fmt.Errorf("%w: %w", errLeaseLost, err)
				}
				return nil
			}
			defer func() { s.leaseHeld = nil }()
			complete = s.sweepUntilComplete(ctx)
		})
		if complete {
			return nil
		}
		if err := s.clock().Sleep(ctx, leaseRetry); err != nil {
			return err
		}
	}
}

func (s *Sweeper) sweepUntilComplete(ctx context.Context) bool {
	for ctx.Err() == nil {
		if err := s.leaseHeld(); err != nil {
			s.Logger.Warn("webhook redelivery takes its lease again before it asks GitHub anything more", append(s.hookAttrs(), "error", err)...)
			return false
		}
		report, err := s.sweepAndReport(ctx)
		if err == nil && report.Complete {
			running, err := s.claimRuns()
			if err == nil && !running {
				return true
			}
			s.Logger.Info("webhook redelivery makes one more pass, since a claim may still run", append(s.hookAttrs(), "error", err)...)
		}
		if errors.Is(err, errLeaseLost) || report.Capped {
			continue
		}
		if s.clock().Sleep(ctx, jittered(Interval)) != nil {
			return false
		}
	}
	return false
}

func (s *Sweeper) claimRuns() (bool, error) {
	now := s.now()
	open, _, err := s.openDue(now, now.Add(claimDeadline()), true)
	return slices.ContainsFunc(open, func(stored openRecord) bool {
		return stored.record.InFlight && now.Before(stored.record.claimEndsAt())
	}), err
}
