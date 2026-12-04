package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// IssueNewestEventID is the id of the newest event of the issue whose key the SQL expression key
// names, as a scalar subquery: null for an issue with no event, since the subquery then answers no
// row. It is grouped by issue_key, which turns off the planner's min/max rewrite (order by id desc
// limit 1), whose backward scan of the primary key would pass every newer event of other issues.
// The broker's append (events.Broker) and the boot fill (FillIssueLastEventIDs) read it;
// migration 20261203094525's triggers write the same read in their own SQL.
func IssueNewestEventID(key string) string {
	return `(select max(e.id) from events e where e.issue_key = ` + key + ` group by e.issue_key)`
}

// IssueLastEventOnConflict is the conflict clause of an insert into issue_last_event aliased
// alias: the row an issue already has takes the inserted last_event_id only where its own is
// lower, so a newer id another writer stored stays. lineBreak is the line break and indent the
// caller's statement puts before the clause's where. The broker's append (events.Broker) and the
// boot fill (FillIssueLastEventIDs) write it; migration 20261203094525's triggers write the same
// guard in their own SQL.
func IssueLastEventOnConflict(alias, lineBreak string) string {
	return `on conflict (key) do update set last_event_id = excluded.last_event_id` + lineBreak +
		`where ` + alias + `.last_event_id < excluded.last_event_id`
}

// IssueLastEventIDFillBatch is the number of issues with an event and no row of issue_last_event
// that each committed batch of the boot fill locks and writes a row for.
const IssueLastEventIDFillBatch = 1000

// issueLastEventUnfilled is the where clause of the boot fill over the issues aliased i: each issue
// that has an event and no row of issue_last_event, which a batch locks and writes a row for and
// the count after an empty batch counts.
const issueLastEventUnfilled = `where not exists (select 1 from issue_last_event l where l.key = i.key)
			  and exists (select 1 from events e where e.issue_key = i.key)`

const (
	issueLastEventIDFillInitialWait = 100 * time.Millisecond
	issueLastEventIDFillMaxWait     = 2 * time.Second
	issueLastEventIDFillWaitBound   = 5 * time.Minute
)

// issueLastEventIDFill holds the batch size, backoff waits, wait bound and optional test hooks
// for filling issue_last_event. Production boots use FillIssueLastEventIDs with the defaults
// above; tests construct a value with shorter waits and bound directly. Every caller sets the
// first four fields.
type issueLastEventIDFill struct {
	batch       int
	initialWait time.Duration
	maxWait     time.Duration
	waitBound   time.Duration
	afterBatch  func(written int64)
	afterEmpty  func(remaining int64)
}

// FillIssueLastEventIDs writes the row of issue_last_event (migration 20261203094524) of every
// issue whose events were written before 20261203094525's triggers went live, and returns the
// number of rows it wrote. Boot runs it after migrations and before the server listens
// (cmd/dispatch/main.go), so no process of this build serves changed_after over an unfilled table.
//
// Each batch runs in a short transaction that locks up to IssueLastEventIDFillBatch issues that
// have an event and no row, `for no key update skip locked`, and upserts each one's
// max(events.id) under the triggers' guard (a stored row changes only where its id is lower, so a
// newer id written by a concurrent append stays). An append locks its issue's row before it writes
// the issue's row of issue_last_event (events.Broker), so it waits for a batch that holds the
// issue, and a batch skips an issue an append holds rather than wait for it. Because `skip
// locked` can yield an empty batch while another transaction still holds such an issue's row, an
// empty batch is followed by a plain count with no lock wait: while any issue with an event still
// has no row, the fill waits (backing off from 100 ms to 2 s) and tries again, failing if rows
// stay unfilled past 5 minutes.
func (s *Store) FillIssueLastEventIDs(ctx context.Context) (int64, error) {
	return (issueLastEventIDFill{
		batch:       IssueLastEventIDFillBatch,
		initialWait: issueLastEventIDFillInitialWait,
		maxWait:     issueLastEventIDFillMaxWait,
		waitBound:   issueLastEventIDFillWaitBound,
	}).run(ctx, s)
}

func (f issueLastEventIDFill) run(ctx context.Context, s *Store) (int64, error) {
	var written, batches int64
	var waitingSince time.Time
	backoff := duty.Backoff{First: f.initialWait, Max: f.maxWait}

	for {
		rows, err := fillIssueLastEventIDsBatch(ctx, s, f.batch)
		if err != nil {
			return written, err
		}
		if rows > 0 {
			written += rows
			batches++
			waitingSince = time.Time{}
			backoff.Reset()
			slog.Info("dispatch: issue_last_event fill committed a batch", "rows", rows, "written", written, "batches", batches)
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
			`+issueLastEventUnfilled+`
		`).Scan(&remaining); err != nil {
			return written, fmt.Errorf("count the issues with an event and no issue_last_event row: %w", err)
		}
		if remaining == 0 {
			if batches > 0 {
				slog.Info("dispatch: issue_last_event fill finished", "rows", written, "batches", batches)
			}
			return written, nil
		}

		if waitingSince.IsZero() {
			waitingSince = time.Now()
		}
		elapsed := time.Since(waitingSince)
		if elapsed >= f.waitBound {
			return written, fmt.Errorf("fill issue_last_event: %d issue(s) with events still have no row after waiting %s", remaining, f.waitBound)
		}
		if f.afterEmpty != nil {
			f.afterEmpty(remaining)
		}
		if err := clock.Real().Sleep(ctx, min(backoff.Next(), f.waitBound-elapsed)); err != nil {
			return written, err
		}
	}
}

func fillIssueLastEventIDsBatch(ctx context.Context, s *Store, batch int) (int64, error) {
	// A batch is a transaction like any other, so it is marked like any other: nothing it runs
	// may take a second pooled connection while it is open.
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin an issue_last_event fill batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Each issue's newest event id is IssueNewestEventID's grouped read, and its project key the
	// issue row's, which the batch holds.
	tag, err := tx.Exec(ctx, `
		with batch as materialized (
			select i.key, i.project_key
			from issues i
			`+issueLastEventUnfilled+`
			limit $1
			for no key update skip locked
		), computed as (
			select b.key, b.project_key,
			  `+IssueNewestEventID("b.key")+` as max_id
			from batch b
		)
		insert into issue_last_event as l (key, project_key, last_event_id)
		select c.key, c.project_key, c.max_id
		from computed c
		where c.max_id is not null
		`+IssueLastEventOnConflict("l", "\n\t\t  ")+`
	`, batch)
	if err != nil {
		return 0, fmt.Errorf("fill a batch of issue_last_event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit an issue_last_event fill batch: %w", err)
	}
	return tag.RowsAffected(), nil
}
