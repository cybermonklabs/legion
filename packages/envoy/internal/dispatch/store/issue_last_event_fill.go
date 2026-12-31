package store

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// IssueNewestEventID is the id of the newest event of the issue whose key the SQL expression key
// names, as a scalar subquery: null for an issue with no event, since the subquery then answers no
// row. It is grouped by issue_key, which turns off the planner's min/max rewrite (order by id desc
// limit 1), whose backward scan of the primary key would pass every newer event of other issues.
// The broker's append (events.Broker) reads it for an issue with no row of issue_last_event, which,
// once the fill (FillIssueLastEventIDs) has run, is one with no event yet; migration
// 20261203094525's delete trigger writes the same read in its own SQL.
func IssueNewestEventID(key string) string {
	return `(select max(e.id) from events e where e.issue_key = ` + key + ` group by e.issue_key)`
}

// IssueLastEventOnConflict is the conflict clause of an insert into issue_last_event aliased
// alias: the row an issue already has takes the inserted last_event_id only where its own is
// lower, so a newer id another writer stored stays. The broker's append (events.Broker) and the
// fill (FillIssueLastEventIDs) write it; migration 20261203094525's triggers write the same
// guard in their own SQL.
func IssueLastEventOnConflict(alias string) string {
	return `on conflict (key) do update set last_event_id = excluded.last_event_id
		  where ` + alias + `.last_event_id < excluded.last_event_id`
}

// IssueLastEventIDFillEvents is the most events that one reading statement of the fill passes.
const IssueLastEventIDFillEvents = 20000

// IssueLastEventIDFillBatch is the most issues that one writing statement of the fill locks. The
// statement can read each one's row from disk while it holds the locks of those before it.
const IssueLastEventIDFillBatch = 100

const (
	issueLastEventIDFillInitialWait   = 100 * time.Millisecond
	issueLastEventIDFillMaxWait       = 2 * time.Second
	issueLastEventIDFillWaitBound     = 5 * time.Minute
	issueLastEventIDFillProgressEvery = 30 * time.Second
)

type issueLastEventIDFill struct {
	events      int
	batch       int
	initialWait time.Duration
	maxWait     time.Duration
	waitBound   time.Duration
	afterBatch  func(written int64)
	afterEmpty  func(remaining int64)
}

var issueLastEventIDFillInForce = issueLastEventIDFill{
	events:      IssueLastEventIDFillEvents,
	batch:       IssueLastEventIDFillBatch,
	initialWait: issueLastEventIDFillInitialWait,
	maxWait:     issueLastEventIDFillMaxWait,
	waitBound:   issueLastEventIDFillWaitBound,
}

// FillIssueLastEventIDs writes the row of issue_last_event (migration 20261203094524) of every
// issue whose events were written before 20261203094525's triggers went live, and returns the
// number of rows it wrote. The release pass issue-last-event-fill runs it after migrations, in
// `envoy-dispatch migrate` or before a step-off server listens (cmd/dispatch/release_passes.go),
// so no process of this build serves changed_after over an unfilled table.
//
// Every new build runs the pass, so the fill first asks whether any issue with an event has no
// row, and ends there when none has. Otherwise it reads events once, from the newest id down, at
// most IssueLastEventIDFillEvents to a statement, and leaves out each issue that has a row: the
// first id it meets for an issue is the issue's largest. A release before this one serves
// meanwhile, and its writers of an issue wait for whoever holds the issue's row, so no reading
// statement locks one, and none grows with the events of an issue, which keeps each far from the
// role's statement_timeout on a cold disk.
//
// Each writing statement is a transaction of its own that locks up to IssueLastEventIDFillBatch
// issues, `for no key update skip locked`, reads their project keys under that lock and upserts
// their rows under the triggers' guard (IssueLastEventOnConflict), so an id that an append stored
// since the read stays. It skips an issue that another transaction holds rather than wait for it,
// since that transaction can want another issue of the batch. The fill keeps the id it met for a
// skipped issue, because an older range offers a lower one, and offers it again with each later
// write. An issue deleted since the read needs no row and is let go. Once every event is read, the
// fill waits for the issues still held (backing off from 100 ms to 2 s) and fails when none was
// let go for 5 minutes. A fill that stops halfway keeps the rows it wrote, and the next one starts
// again from the newest event.
func (s *Store) FillIssueLastEventIDs(ctx context.Context) (int64, error) {
	return issueLastEventIDFillInForce.run(ctx, s)
}

func (f issueLastEventIDFill) backoff() *duty.Backoff {
	return &duty.Backoff{First: f.initialWait, Max: f.maxWait}
}

func (f issueLastEventIDFill) run(ctx context.Context, s *Store) (int64, error) {
	owed, err := issueLastEventIDsOwed(ctx, s)
	if err != nil || !owed {
		return 0, err
	}

	started := time.Now()
	said := started
	var written int64
	progress := func(message string, held int) {
		if now := time.Now(); now.Sub(said) >= issueLastEventIDFillProgressEvery {
			said = now
			slog.Info(message, "rows", written, "held", held, "elapsed", now.Sub(started))
		}
	}
	newest := map[string]int64{}
	for before := int64(math.MaxInt64); ; {
		first, found, err := readNewestEventIDs(ctx, s, before, f.events)
		if err != nil {
			return written, err
		}
		if first == nil {
			break
		}
		for key, id := range found {
			if _, held := newest[key]; !held {
				newest[key] = id
			}
		}
		rows, err := f.write(ctx, s, newest)
		written += rows
		if err != nil {
			return written, err
		}
		before = *first
		progress("dispatch: issue_last_event fill reads older events", len(newest))
	}

	backoff := f.backoff()
	waitingSince := time.Now()
	for len(newest) > 0 {
		held := len(newest)
		rows, err := f.write(ctx, s, newest)
		written += rows
		if err != nil {
			return written, err
		}
		if len(newest) < held {
			backoff.Reset()
			waitingSince = time.Now()
			continue
		}
		elapsed := time.Since(waitingSince)
		if elapsed >= f.waitBound {
			return written, fmt.Errorf("fill issue_last_event: %d issue(s) with events still have no row after waiting %s", held, f.waitBound)
		}
		progress("dispatch: issue_last_event fill waits for the issues that other transactions hold", held)
		if f.afterEmpty != nil {
			f.afterEmpty(int64(held))
		}
		if err := clock.Real().Sleep(ctx, min(backoff.Next(), f.waitBound-elapsed)); err != nil {
			return written, err
		}
	}
	slog.Info("dispatch: issue_last_event fill finished", "rows", written, "duration", time.Since(started))
	return written, nil
}

func (f issueLastEventIDFill) write(ctx context.Context, s *Store, newest map[string]int64) (int64, error) {
	var written int64
	for keys := range slices.Chunk(slices.Sorted(maps.Keys(newest)), f.batch) {
		rows, held, err := writeIssueLastEventIDs(ctx, s, keys, newest)
		if err != nil {
			return written, err
		}
		for _, key := range keys {
			if !slices.Contains(held, key) {
				delete(newest, key)
			}
		}
		written += rows
		if rows > 0 && f.afterBatch != nil {
			f.afterBatch(rows)
		}
	}
	return written, nil
}

// issueLastEventIDsOwed reads whether an issue with an event has no row of issue_last_event. The
// rowless issues are materialized and each one's event is a scalar subquery with a limit, so the
// planner cannot join events whole: a filled table costs one probe for each issue that never had an
// event, and an unfilled one stops at the first issue that has.
func issueLastEventIDsOwed(ctx context.Context, s *Store) (bool, error) {
	var owed bool
	if err := s.Pool.QueryRow(ctx, `
		with rowless as materialized (
			select i.key from issues i
			where not exists (select 1 from issue_last_event l where l.key = i.key)
		)
		select exists (
			select 1 from rowless r
			where (select true from events e where e.issue_key = r.key limit 1)
		)
	`).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether an issue with an event has no issue_last_event row: %w", err)
	}
	return owed, nil
}

// readNewestEventIDs reads the newest limit events below the id before, and returns the lowest id
// of them, nil when there is none, and the largest id of each issue among them that has no row of
// issue_last_event. It counts events rather than ids, since a gap in the ids can be of any width.
func readNewestEventIDs(ctx context.Context, s *Store, before int64, limit int) (*int64, map[string]int64, error) {
	var first, last *int64
	if err := s.Pool.QueryRow(ctx, `
		select min(id), max(id) from (select id from events where id < $1 order by id desc limit $2) newest
	`, before, limit).Scan(&first, &last); err != nil {
		return nil, nil, fmt.Errorf("read the next range of events for issue_last_event: %w", err)
	}
	if first == nil {
		return nil, nil, nil
	}
	rows, err := s.Pool.Query(ctx, `
		with newest as materialized (
			select e.issue_key, max(e.id) as id
			from events e
			where e.id between $1 and $2 and e.issue_key is not null
			group by e.issue_key
		)
		select n.issue_key, n.id from newest n
		where not exists (select 1 from issue_last_event l where l.key = n.issue_key)
	`, *first, *last)
	if err != nil {
		return nil, nil, fmt.Errorf("read the newest event of each issue for issue_last_event: %w", err)
	}
	found := map[string]int64{}
	var key string
	var id int64
	if _, err := pgx.ForEachRow(rows, []any{&key, &id}, func() error {
		found[key] = id
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the newest event of each issue for issue_last_event: %w", err)
	}
	return first, found, nil
}

func writeIssueLastEventIDs(ctx context.Context, s *Store, keys []string, newest map[string]int64) (int64, []string, error) {
	ids := make([]int64, len(keys))
	for at, key := range keys {
		ids[at] = newest[key]
	}
	var written int64
	var held []string
	if err := s.Pool.QueryRow(ctx, `
		with newest as (
			select n.key, n.id from unnest($1::text[], $2::bigint[]) n(key, id)
		), taken as materialized (
			select i.key, i.project_key, n.id
			from newest n
			join issues i on i.key = n.key
			for no key update of i skip locked
		), written as (
			insert into issue_last_event as l (key, project_key, last_event_id)
			select t.key, t.project_key, t.id from taken t
			`+IssueLastEventOnConflict("l")+`
			returning l.key
		)
		select (select count(*) from written), array(
			select n.key from newest n
			join issues i on i.key = n.key
			where not exists (select 1 from taken t where t.key = n.key)
			  and not exists (select 1 from issue_last_event l where l.key = n.key)
		)
	`, keys, ids).Scan(&written, &held); err != nil {
		return 0, nil, fmt.Errorf("write a batch of issue_last_event: %w", err)
	}
	return written, held, nil
}
