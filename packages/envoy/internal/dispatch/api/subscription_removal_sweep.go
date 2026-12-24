package api

import (
	"context"
	"fmt"
	"time"
)

// removalSweepStartBound is how long into a pass the pending-removal step still starts a removal.
const removalSweepStartBound = 20 * time.Second

// removalSweepStepBound is the pending-removal step's deadline, its database waits included: the
// start bound and then one removal's longest wait (removalSweepBounds: the legacy call, two transfer
// reads and catch-up's request, 14 s), so a removal started just inside the start bound still has
// each call's own bound, and the step ends within 34 s of its start, inside the sweep's minute, so
// the passes keep their interval.
var removalSweepStepBound = removalSweepStartBound + removalSweepBounds.legacy + 2*removalSweepBounds.transfer + removalSweepBounds.catchUp

// resumePendingRemovals is the pending-removal step, the last step of maintenancePass, under the
// maintenance lease, so two passes never overlap. It first reads the transfer bucket's creation time
// and records the bucket's sighting at first sight (sightTransfersBucket); a read that fails is
// logged and stops nothing. It then reads every open removal record, those an older build committed
// among them, and drives them one at a time, the record never tried first, then the oldest last
// attempt (openRemovalRequests): each attempt reads the turn-on record in a statement of its own,
// where a read that fails leaves the record pending, and runs advanceRemoval with the sweep's bounds
// and the record's own stored actor as the completer, and its completion is published as a
// request's is. A "no responders" answer leaves that removal pending and the step goes on, but the
// first call of any attempt that runs out its bound stops the step, and so does the start bound
// (removalSweepStartBound): the rest wait for the next pass, and a removal that timed out, whose
// last attempt is then the newest, goes to the end. The whole step, its database calls among them,
// runs under one deadline on the server's clock (removalSweepStepBound): an attempt that the
// deadline ends is logged and leaves its record pending, as a failed attempt does. A record whose
// legacy lock is held, or for which no slot of the legacy locks is free, is skipped for the pass.
// After its attempt, a record still open is counted once as overdue where its first answer is one
// sweep interval old (countOverdueRemoval).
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

// openRemovalRequests is every removal record that neither subscription.removed nor
// subscription.remove_refused answers, read through the index of the open requests and the index of
// the events that name a request (migrations 20261224190903 and 20261224190904), never a scan of
// events, with subscription_removal_attempts joined to them: a record with no attempt row first, as
// an older build commits one, then by the oldest last attempt, then by request.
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

// sightTransfersBucket reads the transfer bucket's creation time, bounded as a transfer read, and
// inserts the sighting at first sight, with on conflict do nothing, so no later pass moves it. A
// process with no NativeRemoval reads nothing. A failed read is logged and writes nothing.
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

// countOverdueRemoval counts record as overdue once, after the pass's own attempt left it open,
// where its first answer is one sweep interval old or older: one update, which only a row not yet
// counted matches, marks it, and the counter rises by the rows it returned, so a removal is counted
// once whichever process holds the lease, and one the pass completed, whose row the completion
// deleted, never. Each count writes the overdue line.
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
