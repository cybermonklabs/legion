package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// IssueLastEventIDFillBatch is the number of unfilled issues each committed batch locks and
// updates when filling issues.last_event_id at boot.
const IssueLastEventIDFillBatch = 1000

const (
	issueLastEventIDFillInitialWait = 100 * time.Millisecond
	issueLastEventIDFillMaxWait     = 2 * time.Second
	issueLastEventIDFillWaitBound   = 5 * time.Minute
)

// issueLastEventIDFill holds the batch size, backoff waits, wait bound and optional test hooks
// for filling issues.last_event_id. Production boots use FillIssueLastEventIDs with the defaults
// above; tests construct a value with shorter waits and bound directly.
type issueLastEventIDFill struct {
	batch       int
	initialWait time.Duration
	maxWait     time.Duration
	waitBound   time.Duration
	afterBatch  func(written int64)
	afterEmpty  func(remaining int64)
}

// FillIssueLastEventIDs fills issues.last_event_id (migration 20261203094524) for every issue
// whose events were written before 20261203094525's triggers went live, and returns the number
// of rows it filled. Boot runs it after migrations and before the server listens
// (cmd/dispatch/main.go), so no process of this build serves changed_after over an unfilled column.
//
// Each batch runs in a short transaction that locks up to IssueLastEventIDFillBatch unfilled
// issues with events `for no key update skip locked` and writes each row's max(events.id) under
// the trigger's guard (only where last_event_id is still null or lower, so a newer id written by
// a concurrent append stays). Because `skip locked` can yield an empty batch while another
// transaction still holds an unfilled issue row, an empty batch is followed by a plain count with
// no lock wait: while any issue with an event still has a null last_event_id, the fill waits
// (backing off from 100 ms to 2 s) and tries again, failing if rows stay unfilled past 5 minutes.
func (s *Store) FillIssueLastEventIDs(ctx context.Context) (int64, error) {
	return (issueLastEventIDFill{
		batch:       IssueLastEventIDFillBatch,
		initialWait: issueLastEventIDFillInitialWait,
		maxWait:     issueLastEventIDFillMaxWait,
		waitBound:   issueLastEventIDFillWaitBound,
	}).run(ctx, s)
}

func (f issueLastEventIDFill) run(ctx context.Context, s *Store) (int64, error) {
	batch := f.batch
	if batch <= 0 {
		batch = IssueLastEventIDFillBatch
	}
	initialWait := f.initialWait
	if initialWait <= 0 {
		initialWait = issueLastEventIDFillInitialWait
	}
	maxWait := f.maxWait
	if maxWait <= 0 {
		maxWait = issueLastEventIDFillMaxWait
	}
	waitBound := f.waitBound
	if waitBound <= 0 {
		waitBound = issueLastEventIDFillWaitBound
	}

	var written, batches int64
	var waitingSince time.Time
	wait := initialWait

	for {
		rows, err := fillIssueLastEventIDsBatch(ctx, s, batch)
		if err != nil {
			return written, err
		}
		if rows > 0 {
			written += rows
			batches++
			waitingSince = time.Time{}
			wait = initialWait
			slog.Info("dispatch: issues.last_event_id fill committed a batch", "rows", rows, "written", written, "batches", batches)
			if f.afterBatch != nil {
				f.afterBatch(rows)
			}
			continue
		}

		// A pass that locked nothing under `skip locked` does not prove no unfilled issue remains:
		// another transaction may hold the last unfilled row. Count with a plain read (no lock wait).
		var remaining int64
		if err := s.Pool.QueryRow(ctx, `
			select count(*)
			from issues i
			where i.last_event_id is null
			  and exists (select 1 from events e where e.issue_key = i.key)
		`).Scan(&remaining); err != nil {
			return written, fmt.Errorf("count unfilled issues.last_event_id rows: %w", err)
		}
		if remaining == 0 {
			if batches > 0 {
				slog.Info("dispatch: issues.last_event_id fill finished", "rows", written, "batches", batches)
			}
			return written, nil
		}

		if waitingSince.IsZero() {
			waitingSince = time.Now()
			wait = initialWait
		}
		elapsed := time.Since(waitingSince)
		if elapsed >= waitBound {
			return written, fmt.Errorf("fill issues.last_event_id: %d issue(s) with events still have a null last_event_id after waiting %s", remaining, waitBound)
		}
		if f.afterEmpty != nil {
			f.afterEmpty(remaining)
		}

		sleepFor := min(wait, waitBound-elapsed)
		timer := time.NewTimer(sleepFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return written, ctx.Err()
		case <-timer.C:
		}
		wait = min(wait*2, maxWait)
	}
}

func fillIssueLastEventIDsBatch(ctx context.Context, s *Store, batch int) (int64, error) {
	// A batch is a transaction like any other, so it is marked like any other: nothing it runs
	// may take a second pooled connection while it is open.
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin an issues.last_event_id fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	// Each issue's max(events.id) is grouped by issue_key, which turns off the planner's min/max
	// rewrite (order by id desc limit 1), whose backward scan of the primary key would pass every
	// newer event of other issues.
	tag, err := tx.Exec(ctx, `
		with batch as materialized (
			select i.key
			from issues i
			where i.last_event_id is null
			  and exists (select 1 from events e where e.issue_key = i.key)
			limit $1
			for no key update skip locked
		), computed as (
			select b.key,
			  (select max(e.id) from events e where e.issue_key = b.key group by e.issue_key) as max_id
			from batch b
		)
		update issues i
		set last_event_id = c.max_id
		from computed c
		where i.key = c.key
		  and c.max_id is not null
		  and (i.last_event_id is null or i.last_event_id < c.max_id)
	`, batch)
	if err != nil {
		return 0, fmt.Errorf("fill a batch of issues.last_event_id: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit an issues.last_event_id fill batch: %w", err)
	}
	return tag.RowsAffected(), nil
}
