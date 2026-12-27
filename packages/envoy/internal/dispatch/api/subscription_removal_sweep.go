package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const removalSweepStartBound = 20 * time.Second

var removalSweepStepBound = removalSweepStartBound + removalSweepBounds.legacy + 2*removalSweepBounds.transfer + removalSweepBounds.catchUp

func (s *server) resumePendingRemovals(ctx context.Context) error {
	if s.deps.Store == nil {
		return nil
	}
	clk := s.clock()
	started := clk.Now()
	ctx, cancel := clk.WithTimeout(ctx, removalSweepStepBound)
	defer cancel()
	s.sightTransfersBucket(ctx)
	records, err := s.openRemovalRequests(ctx)
	if err != nil {
		return err
	}
	for _, record := range records {
		if clk.Now().Sub(started) >= removalSweepStartBound {
			return nil
		}
		step, err := ReadTurnOnRecord(ctx, s.deps.Store.Pool)
		if err != nil {
			s.log().Warn("dispatch: the pending-removal step could not read the native removal step's turn-on record; the removal stays pending",
				"request_event_id", record.RequestID, "error", err)
			s.countOverdueRemoval(ctx, record)
			continue
		}
		outcome, err := s.advanceRemoval(ctx, step, record, record.By, removalSweepBounds)
		if err != nil {
			s.log().Warn("dispatch: a pending removal's attempt failed; the removal stays pending",
				"request_event_id", record.RequestID, "error", err)
			s.countOverdueRemoval(ctx, record)
			continue
		}
		switch outcome.end {
		case removalCompleted:
			if outcome.event != nil {
				s.publish(ctx, *outcome.event)
			}
		case removalRefused, removalSkipped:
		default:
			s.log().Info("dispatch: a pending removal stays pending after the sweep's attempt",
				"request_event_id", record.RequestID, "cause", outcome.cause)
			s.countOverdueRemoval(ctx, record)
		}
		if outcome.timedOut {
			return nil
		}
	}
	return nil
}

func (s *server) openRemovalRequests(ctx context.Context) ([]pendingRemoval, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, openRemovalRequestsRead)
	if err != nil {
		return nil, fmt.Errorf("read the open removals: %w", err)
	}
	defer rows.Close()
	var records []pendingRemoval
	for rows.Next() {
		record, err := scanPendingRemoval(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

const openRemovalRequestsRead = `
	select ` + pendingRemovalColumns + `
	from events e
	left join subscription_removal_attempts a on a.request_event_id = e.id
	where e.type = 'subscription.remove_requested'
	  and coalesce(e.payload ->> 'pending', 'false') = 'true'
	  and not exists (
		select 1 from events ending
		where ending.type in ('subscription.removed', 'subscription.remove_refused')
		  and (ending.payload ->> 'request_event_id')::bigint = e.id
	  )
	order by a.last_tried_at asc nulls first, e.id`

// RecordTransfersSighting records created as KV_envoy_transfers' creation time in
// envoy_transfers_sighting, in place of any sighting there, so that removals route by the bucket's
// states again. It answers the creation time it replaced, nil where there was none, and the one it
// recorded, to the microsecond.
func RecordTransfersSighting(ctx context.Context, pool *store.Pool, created time.Time) (replaced *time.Time, recorded time.Time, err error) {
	if err := pool.QueryRow(ctx, `
		with replaced as (select created_at from envoy_transfers_sighting where id),
		recorded as (
			insert into envoy_transfers_sighting (created_at) values ($1)
			on conflict (id) do update set created_at = excluded.created_at, sighted_at = excluded.sighted_at
			returning created_at
		)
		select (select created_at from replaced), created_at from recorded
	`, created).Scan(&replaced, &recorded); err != nil {
		return nil, time.Time{}, fmt.Errorf("record the transfer bucket's sighting: %w", err)
	}
	return replaced, recorded, nil
}

func (s *server) sightTransfersBucket(ctx context.Context) {
	remover := s.deps.NativeRemoval
	if remover == nil {
		return
	}
	readCtx, cancel := s.clock().WithTimeout(ctx, removalSweepBounds.transfer)
	created, present, err := remover.TransferBucket(readCtx)
	cancel()
	if err != nil {
		s.log().Warn("dispatch: the pending-removal step could not read the transfer bucket; its sighting waits for a later pass", "error", err)
		return
	}
	if !present {
		return
	}
	if _, err := s.deps.Store.Pool.Exec(ctx, `
		insert into envoy_transfers_sighting (created_at) values ($1) on conflict (id) do nothing
	`, created); err != nil {
		s.log().Warn("dispatch: the pending-removal step could not record the transfer bucket's sighting", "error", err)
	}
}

func (s *server) countOverdueRemoval(ctx context.Context, record pendingRemoval) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		update subscription_removal_attempts set overdue_counted = true
		where request_event_id = $1 and not overdue_counted
		  and first_answered_at <= now() - make_interval(secs => $2)
		returning request_event_id
	`, record.RequestID, MaintenanceSweepInterval.Seconds())
	if err != nil {
		s.log().Warn("dispatch: the pending-removal step could not count an overdue removal", "request_event_id", record.RequestID, "error", err)
		return
	}
	defer rows.Close()
	counted := int64(0)
	for rows.Next() {
		counted++
	}
	if rows.Err() != nil {
		s.log().Warn("dispatch: the pending-removal step could not count an overdue removal", "request_event_id", record.RequestID, "error", rows.Err())
		return
	}
	if counted > 0 {
		s.removalMarks.overdue.Add(counted)
		s.log().Warn(followRemovalOverdueLine, "request_event_id", record.RequestID, "session", record.SessionID)
	}
}
