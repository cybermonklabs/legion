package docs

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

// SettlementResumeInterval is the default interval at which the server arms the settlements
// documents still owe that no settlement committed. RunSettlementResumption uses it when neither
// the service's resume period nor its interval is set. Either, which only a test sets (the
// server's DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD, else DISPATCH_TEST_LEASE_INTERVAL), replaces the
// ticker and lease period, not settlementResumeAge.
const SettlementResumeInterval = time.Minute

const settlementResumeAge = time.Minute

const settlementResumeBatch = 50

const settlementResumptionLease = "settlement-resumption"

// RunSettlementResumption arms the settlement of the documents owing one past settlementResumeAge,
// at most settlementResumeBatch of them in a pass, at start and every period until ctx ends.
// Each pass runs under settlementResumptionLease, so only one process runs it per period.
// Production uses SettlementResumeInterval; a test selects a cadence, the service's resume period
// first and then interval, without changing the age threshold or the deadlines on lease
// statements. A document nobody opens can still settle whether or not its issue is closed: its ask
// blocks reach the open asks, or are saved resolved on a closed issue.
// It picks untried documents first and then the oldest tried_at, recording each try in
// doc_settlements_pending.tried_at so the next lease holder reads the same order.
func (s *Service) RunSettlementResumption(ctx context.Context, leases duty.Leases, interval time.Duration) {
	period := cmp.Or(s.resumePeriod, interval)
	if period <= 0 {
		period = SettlementResumeInterval
	}
	duty.RunLeasedTo(ctx, s.logger, leases, settlementResumptionLease, period, duty.TickAtStart, func(ctx context.Context) {
		if err := s.resumeOwedSettlements(ctx, settlementResumeAge); err != nil && ctx.Err() == nil {
			s.log().Error("dispatch: resume owed document settlements", "error", err)
		}
	})
}

func (s *Service) resumeOwedSettlements(ctx context.Context, age time.Duration) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	rows, err := s.store.Pool.Query(ctx, `
		select p.artifact_id::text from doc_settlements_pending p
		where p.marked_at <= now() - make_interval(secs => $1)
			and not exists (
				select from artifact_deletions d
				where d.artifact_id = p.artifact_id and d.deleted_at is not null
			)
		order by p.tried_at is not null, p.tried_at, p.marked_at
		limit $2
	`, age.Seconds(), settlementResumeBatch)
	if err != nil {
		return fmt.Errorf("read owed document settlements: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read owed document settlements: %w", err)
	}
	if len(candidates) == 0 {
		return nil
	}
	rows, err = s.store.Pool.Query(ctx, `
		with picked as (
			select artifact_id from doc_settlements_pending
			where artifact_id = any($1::uuid[]) and marked_at <= now() - make_interval(secs => $2)
			for update skip locked
		)
		update doc_settlements_pending p set tried_at = now()
		from picked where p.artifact_id = picked.artifact_id
		returning p.artifact_id::text
	`, candidates, age.Seconds())
	if err != nil {
		return fmt.Errorf("pick owed document settlements: %w", err)
	}
	var rooms []string
	for rows.Next() {
		var room string
		if err := rows.Scan(&room); err != nil {
			rows.Close()
			return fmt.Errorf("scan owed document settlement: %w", err)
		}
		rooms = append(rooms, room)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("pick owed document settlements: %w", err)
	}
	for _, room := range rooms {
		s.scheduleSettle(room)
	}
	if len(rooms) > 0 {
		s.hooks.countSettlementResumption(rooms, s.clock.Now())
		s.log().Info("dispatch: resumed owed document settlements", "documents", len(rooms))
	}
	return nil
}
