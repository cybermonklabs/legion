//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheLastEventIDFillLeavesNoIssueWithAnEventUnfilled holds store.FillIssueLastEventIDs and
// the insert trigger's unfilled-row path to their contract: every issue with an event ends with a
// row of issue_last_event at its largest event id and its own project, an issue with no event has
// no row, a locked issue is never skipped for good and gets no older id, an issue held past the
// wait bound fails the fill, no writer of an issue waits for the fill to read events, and a second
// fill changes nothing and reads no range of events.
//
// To stage rows "written before the migration" on a migrated test database, the test inserts the
// issue and its events and then deletes the issue's row of issue_last_event directly rather than
// disabling triggers. That produces the exact state a deployment holds right after the table and
// trigger migrations commit and before the fill runs, while keeping the live trigger enabled
// for subsequent writes (such as the post-trigger COPY of a lower event id).
func TestTheLastEventIDFillLeavesNoIssueWithAnEventUnfilled(t *testing.T) {
	t.Parallel()

	seedProject := func(t *testing.T, ctx context.Context, s *Store) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee)
			values ('PA', 'Project A', 'alice')
		`); err != nil {
			t.Fatalf("seed project: %v", err)
		}
	}

	seedIssue := func(t *testing.T, ctx context.Context, s *Store, number int) string {
		t.Helper()
		key := fmt.Sprintf("PA-%d", number)
		if _, err := s.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'PA', $2, $3, '{"kind":"user","id":"alice"}', $4)
		`, key, number, fmt.Sprintf("Issue %d", number), fmt.Sprintf("r%04d", number)); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
		return key
	}

	insertEvent := func(t *testing.T, ctx context.Context, s *Store, issueKey string, seq int, id *int64) int64 {
		t.Helper()
		var got int64
		if id != nil {
			if err := s.Pool.QueryRow(ctx, `
				insert into events (id, issue_key, seq, type, actor, payload, notify)
				values ($1, $2, $3, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)
				returning id
			`, *id, issueKey, seq).Scan(&got); err != nil {
				t.Fatalf("insert event id=%d on %s: %v", *id, issueKey, err)
			}
		} else {
			if err := s.Pool.QueryRow(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, $2, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)
				returning id
			`, issueKey, seq).Scan(&got); err != nil {
				t.Fatalf("insert event on %s: %v", issueKey, err)
			}
		}
		return got
	}

	unfillLastEventIDs := func(t *testing.T, ctx context.Context, s *Store, keys ...string) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `
			delete from issue_last_event where key = any($1::text[])
		`, keys); err != nil {
			t.Fatalf("delete the issue_last_event rows of %v: %v", keys, err)
		}
	}

	readLastEventID := func(t *testing.T, ctx context.Context, s *Store, key string) *int64 {
		t.Helper()
		var got *int64
		if err := s.Pool.QueryRow(ctx, `select (select l.last_event_id from issue_last_event l where l.key = $1)`, key).Scan(&got); err != nil {
			t.Fatalf("read last_event_id of %s: %v", key, err)
		}
		return got
	}

	assertEveryIssueMatchesEvents := func(t *testing.T, ctx context.Context, s *Store) {
		t.Helper()
		rows, err := s.Pool.Query(ctx, `
			select i.key, l.last_event_id,
			       (select max(e.id) from events e where e.issue_key = i.key) as want_id,
			       l.key is null or l.project_key = i.project_key as project_holds
			from issues i
			left join issue_last_event l on l.key = i.key
			order by i.key
		`)
		if err != nil {
			t.Fatalf("compare issue_last_event with events: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var got, want *int64
			var projectHolds bool
			if err := rows.Scan(&key, &got, &want, &projectHolds); err != nil {
				t.Fatalf("scan comparison row: %v", err)
			}
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("issue %s: last_event_id = %v, want %v", key, got, want)
			}
			if !projectHolds {
				t.Fatalf("issue %s: its row of issue_last_event names another project than the issue's", key)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate comparison rows: %v", err)
		}
	}

	assertSecondFillNoOp := func(t *testing.T, ctx context.Context, s *Store) {
		t.Helper()
		again, err := s.FillIssueLastEventIDs(ctx)
		if err != nil {
			t.Fatalf("second FillIssueLastEventIDs: %v", err)
		}
		if again != 0 {
			t.Fatalf("second FillIssueLastEventIDs wrote %d rows, want 0", again)
		}
	}

	t.Run("one row locked for the first pass and released after it", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		noEvent := seedIssue(t, ctx, s, 0)
		var filledKeys []string
		for i := 1; i <= 4; i++ {
			k := seedIssue(t, ctx, s, i)
			insertEvent(t, ctx, s, k, 1, nil)
			filledKeys = append(filledKeys, k)
		}
		unfillLastEventIDs(t, ctx, s, filledKeys...)

		holderConn := connectForTest(t, ctx, s)
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holderTx.Rollback(ctx) }()
		var locked string
		if err := holderTx.QueryRow(ctx, `select key from issues where key = $1 for no key update`, filledKeys[0]).Scan(&locked); err != nil {
			t.Fatalf("lock %s: %v", filledKeys[0], err)
		}

		var releaseOnce sync.Once
		var releaseErr error
		fill := issueLastEventIDFill{
			events:      10,
			batch:       2,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   5 * time.Second,
			hooks: issueLastEventIDFillHooks{afterBatch: func(written int64) {
				releaseOnce.Do(func() {
					releaseErr = holderTx.Rollback(ctx)
				})
			}},
		}
		written, err := fill.run(ctx, s)
		if err != nil {
			t.Fatalf("fill: %v", err)
		}
		if releaseErr != nil {
			t.Fatalf("release holder tx: %v", releaseErr)
		}
		if written != 4 {
			t.Fatalf("fill wrote %d rows, want 4", written)
		}
		if got := readLastEventID(t, ctx, s, noEvent); got != nil {
			t.Fatalf("eventless issue %s last_event_id = %d, want null", noEvent, *got)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("last unfilled row held locked across an otherwise empty pass", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		noEvent := seedIssue(t, ctx, s, 0)
		k1 := seedIssue(t, ctx, s, 1)
		k2 := seedIssue(t, ctx, s, 2)
		insertEvent(t, ctx, s, k1, 1, nil)
		insertEvent(t, ctx, s, k2, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		holderConn := connectForTest(t, ctx, s)
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holderTx.Rollback(ctx) }()
		var locked string
		if err := holderTx.QueryRow(ctx, `select key from issues where key = $1 for no key update`, k2).Scan(&locked); err != nil {
			t.Fatalf("lock %s: %v", k2, err)
		}

		emptyPasses := make(chan int64, 4)
		type fillResult struct {
			written int64
			err     error
		}
		done := make(chan fillResult, 1)
		go func() {
			fill := issueLastEventIDFill{
				events:      10,
				batch:       10,
				initialWait: 10 * time.Millisecond,
				maxWait:     20 * time.Millisecond,
				waitBound:   5 * time.Second,
				hooks: issueLastEventIDFillHooks{afterEmpty: func(remaining int64) {
					select {
					case emptyPasses <- remaining:
					default:
					}
				}},
			}
			written, err := fill.run(ctx, s)
			done <- fillResult{written: written, err: err}
		}()

		for pass := 1; pass <= 2; pass++ {
			remaining := testwait.Receive(t, fmt.Sprintf("empty pass %d while %s is locked", pass, k2), emptyPasses)
			if remaining != 1 {
				t.Fatalf("empty pass %d remaining = %d, want 1", pass, remaining)
			}
			select {
			case res := <-done:
				t.Fatalf("fill returned before locked row %s was released: written=%d err=%v", k2, res.written, res.err)
			default:
			}
		}

		if err := holderTx.Rollback(ctx); err != nil {
			t.Fatalf("release holder tx: %v", err)
		}

		res := testwait.Receive(t, "fill completion after releasing last locked row", done)
		if res.err != nil {
			t.Fatalf("fill: %v", res.err)
		}
		if res.written != 2 {
			t.Fatalf("fill wrote %d rows, want 2", res.written)
		}
		if got := readLastEventID(t, ctx, s, noEvent); got != nil {
			t.Fatalf("eventless issue %s last_event_id = %d, want null", noEvent, *got)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("row held past the bound fails the fill", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		k1 := seedIssue(t, ctx, s, 1)
		insertEvent(t, ctx, s, k1, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1)

		holderConn := connectForTest(t, ctx, s)
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holderTx.Rollback(ctx) }()
		var locked string
		if err := holderTx.QueryRow(ctx, `select key from issues where key = $1 for no key update`, k1).Scan(&locked); err != nil {
			t.Fatalf("lock %s: %v", k1, err)
		}

		fill := issueLastEventIDFill{
			events:      10,
			batch:       10,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   60 * time.Millisecond,
		}
		_, err = fill.run(ctx, s)
		if err == nil {
			t.Fatal("fill succeeded while an unfilled issue row stayed locked past the bound; want an error")
		}
		if !strings.Contains(err.Error(), "issue_last_event") {
			t.Fatalf("fill error = %q, want it to name issue_last_event", err.Error())
		}
	})

	t.Run("events before the migration with ids out of seq order", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		k1 := seedIssue(t, ctx, s, 1)
		id100 := int64(100)
		id90 := int64(90)
		insertEvent(t, ctx, s, k1, 1, &id100)
		insertEvent(t, ctx, s, k1, 2, &id90)
		unfillLastEventIDs(t, ctx, s, k1)

		written, err := s.FillIssueLastEventIDs(ctx)
		if err != nil {
			t.Fatalf("FillIssueLastEventIDs: %v", err)
		}
		if written != 1 {
			t.Fatalf("FillIssueLastEventIDs wrote %d rows, want 1", written)
		}
		got := readLastEventID(t, ctx, s, k1)
		if got == nil || *got != 100 {
			t.Fatalf("%s last_event_id = %v, want 100 (not 90)", k1, got)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("event 100 before trigger and COPY of event 90 after trigger before fill", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		k1 := seedIssue(t, ctx, s, 1)
		id100 := int64(100)
		insertEvent(t, ctx, s, k1, 1, &id100)
		unfillLastEventIDs(t, ctx, s, k1)

		if _, err := s.Pool.CopyFrom(
			ctx,
			pgx.Identifier{"events"},
			[]string{"id", "issue_key", "seq", "type", "actor", "payload", "notify"},
			pgx.CopyFromRows([][]any{
				{int64(90), k1, 2, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
			}),
		); err != nil {
			t.Fatalf("COPY event 90: %v", err)
		}
		gotBeforeFill := readLastEventID(t, ctx, s, k1)
		if gotBeforeFill == nil || *gotBeforeFill != 100 {
			t.Fatalf("after COPY of 90 over pre-trigger 100, %s last_event_id = %v, want 100", k1, gotBeforeFill)
		}

		written, err := s.FillIssueLastEventIDs(ctx)
		if err != nil {
			t.Fatalf("FillIssueLastEventIDs: %v", err)
		}
		if written != 0 {
			t.Fatalf("FillIssueLastEventIDs wrote %d rows after trigger already set 100, want 0", written)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("an earlier build's append reads no older event of its issue, however far the rows lie from the order of their ids, and none once the issue has its row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1 := seedIssue(t, ctx, s, 1)
		if _, err := s.Pool.Exec(ctx, `
			insert into events (id, issue_key, seq, type, actor, payload, notify)
			select seq, $1, seq, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false
			from generate_series(1, 5000) seq order by md5(seq::text)
		`, k1); err != nil {
			t.Fatalf("seed the events of %s: %v", k1, err)
		}
		if _, err := s.Pool.Exec(ctx, `select setval('events_id_seq', 5000)`); err != nil {
			t.Fatalf("set the events sequence past the seeded ids: %v", err)
		}
		unfillLastEventIDs(t, ctx, s, k1)
		if _, err := s.Pool.Exec(ctx, `analyze events`); err != nil {
			t.Fatalf("analyze events: %v", err)
		}

		tx, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		rowsRead := func() int64 {
			t.Helper()
			var read int64
			if err := tx.QueryRow(ctx, `
				select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0) from pg_stat_xact_user_tables where relname = 'events'
			`).Scan(&read); err != nil {
				t.Fatalf("read the transaction's counts of events: %v", err)
			}
			return read
		}
		appendReads := func(seq int) int64 {
			t.Helper()
			before := rowsRead()
			if _, err := tx.Exec(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, $2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
			`, k1, seq); err != nil {
				t.Fatalf("append event %d: %v", seq, err)
			}
			return rowsRead() - before
		}
		if read := appendReads(5001); read > 100 {
			t.Errorf("the append to the issue with no row read %d events, want at most 100 of its 5,001", read)
		}
		if read := appendReads(5002); read != 0 {
			t.Errorf("the append to the issue with its row read %d events, want none", read)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the append: %v", err)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("one insert for two issues with no row keeps the newer id each has", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1, k2 := seedIssue(t, ctx, s, 1), seedIssue(t, ctx, s, 2)
		id100, id50 := int64(100), int64(50)
		insertEvent(t, ctx, s, k1, 1, &id100)
		insertEvent(t, ctx, s, k2, 1, &id50)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		if _, err := s.Pool.Exec(ctx, `
			insert into events (id, issue_key, seq, type, actor, payload, notify)
			values (90, $1, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false),
			       (200, $2, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
		`, k1, k2); err != nil {
			t.Fatalf("insert an event of each issue: %v", err)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("append during the fill keeps its new id", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		k1 := seedIssue(t, ctx, s, 1)
		k2 := seedIssue(t, ctx, s, 2)
		k3 := seedIssue(t, ctx, s, 3)
		id10, id20, id30 := int64(10), int64(20), int64(30)
		insertEvent(t, ctx, s, k1, 1, &id10)
		insertEvent(t, ctx, s, k2, 1, &id20)
		insertEvent(t, ctx, s, k3, 1, &id30)
		if _, err := s.Pool.Exec(ctx, `select setval('events_id_seq', 400)`); err != nil {
			t.Fatalf("advance events_id_seq: %v", err)
		}
		unfillLastEventIDs(t, ctx, s, k1, k2, k3)

		holderConn := connectForTest(t, ctx, s)
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holderTx.Rollback(ctx) }()
		var locked string
		if err := holderTx.QueryRow(ctx, `select key from issues where key = $1 for no key update`, k3).Scan(&locked); err != nil {
			t.Fatalf("lock %s: %v", k3, err)
		}

		var once sync.Once
		var appendErr error
		var appendedK3 int64
		var appendedOtherKey string
		var appendedOtherID int64

		fill := issueLastEventIDFill{
			events:      10,
			batch:       1,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   5 * time.Second,
			hooks: issueLastEventIDFillHooks{afterBatch: func(written int64) {
				once.Do(func() {
					if err := holderTx.QueryRow(ctx, `
						insert into events (issue_key, seq, type, actor, payload, notify)
						values ($1, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
						returning id
					`, k3).Scan(&appendedK3); err != nil {
						appendErr = fmt.Errorf("append on held %s: %w", k3, err)
						return
					}
					if err := holderTx.Commit(ctx); err != nil {
						appendErr = fmt.Errorf("commit holder tx: %w", err)
						return
					}
					var key string
					err := s.Pool.QueryRow(ctx, `
						select i.key from issues i
						where i.key = any($1::text[]) and not exists (select 1 from issue_last_event l where l.key = i.key)
						limit 1
					`, []string{k1, k2}).Scan(&key)
					if err != nil {
						appendErr = fmt.Errorf("find remaining unfilled issue: %w", err)
						return
					}
					appendedOtherKey = key
					if err := s.Pool.QueryRow(ctx, `
						insert into events (issue_key, seq, type, actor, payload, notify)
						values ($1, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
						returning id
					`, key).Scan(&appendedOtherID); err != nil {
						appendErr = fmt.Errorf("append on unfilled %s: %w", key, err)
						return
					}
				})
			}},
		}

		if _, err := fill.run(ctx, s); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if appendErr != nil {
			t.Fatalf("concurrent append during fill: %v", appendErr)
		}
		if got := readLastEventID(t, ctx, s, k3); got == nil || *got != appendedK3 {
			t.Fatalf("%s last_event_id = %v, want newly appended %d", k3, got, appendedK3)
		}
		if got := readLastEventID(t, ctx, s, appendedOtherKey); got == nil || *got != appendedOtherID {
			t.Fatalf("%s last_event_id = %v, want newly appended %d", appendedOtherKey, got, appendedOtherID)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	// traced is s over a pool of its own, which calls after with the text of each statement once it
	// ends. The locks of a statement outside an explicit transaction are gone by then, so a writer
	// that after runs cannot wait for them: traced itself fails a statement that locks issues and
	// reads events.
	traced := func(t *testing.T, s *Store, after func(sql string)) *Store {
		t.Helper()
		return &Store{Pool: tracedProcessPool(t, s, 2, statementEnd(func(sql string) {
			if strings.Contains(sql, "for no key update") && strings.Contains(sql, "from events") {
				t.Errorf("one statement of the fill locks issues and reads events:\n%s", sql)
			}
			after(sql)
		}))}
	}

	// readsNewest is whether sql is the statement of the fill that reads the issues' newest events.
	readsNewest := func(sql string) bool { return strings.Contains(sql, "max(e.id)") }

	// besideTheRead runs change once, on a connection that waits at most a second for a lock, when
	// the fill has read the newest event of an issue and not yet written its row.
	besideTheRead := func(t *testing.T, ctx context.Context, s *Store, change string, args ...any) *Store {
		t.Helper()
		writer := connectForTest(t, ctx, s)
		if _, err := writer.Exec(ctx, `set lock_timeout = '1s'`); err != nil {
			t.Fatalf("bound the writer's lock wait: %v", err)
		}
		ran := false
		t.Cleanup(func() {
			if !ran {
				t.Error("the fill read no issue's newest event")
			}
		})
		return traced(t, s, func(sql string) {
			if ran || !readsNewest(sql) {
				return
			}
			ran = true
			if _, err := writer.Exec(ctx, change, args...); err != nil {
				t.Errorf("a writer beside the fill's read: %v", err)
			}
		})
	}

	t.Run("an append commits between the read and the write", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1, k2 := seedIssue(t, ctx, s, 1), seedIssue(t, ctx, s, 2)
		before := insertEvent(t, ctx, s, k1, 1, nil)
		insertEvent(t, ctx, s, k2, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		fill := besideTheRead(t, ctx, s, `
			with held as materialized (select key from issues where key = $1 for no key update)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false from held
		`, k1)
		if _, err := fill.FillIssueLastEventIDs(ctx); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if got := readLastEventID(t, ctx, s, k1); got == nil || *got <= before {
			t.Fatalf("%s last_event_id = %v, want the id of the event appended after %d", k1, got, before)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("an issue moves to another project between the read and the write", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		if _, err := s.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('PZ', 'Moved to', 'alice');
			alter table issues disable trigger issues_key_has_project_prefix
		`); err != nil {
			t.Fatalf("make a project to move to: %v", err)
		}
		k1 := seedIssue(t, ctx, s, 1)
		insertEvent(t, ctx, s, k1, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1)

		fill := besideTheRead(t, ctx, s, `update issues set project_key = 'PZ' where key = $1`, k1)
		if _, err := fill.FillIssueLastEventIDs(ctx); err != nil {
			t.Fatalf("fill: %v", err)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("an issue deleted between the read and the write holds nothing up", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1, k2 := seedIssue(t, ctx, s, 1), seedIssue(t, ctx, s, 2)
		insertEvent(t, ctx, s, k1, 1, nil)
		insertEvent(t, ctx, s, k2, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		fill := issueLastEventIDFill{
			events:      10,
			batch:       10,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   60 * time.Millisecond,
		}
		written, err := fill.run(ctx, besideTheRead(t, ctx, s, `
			with emptied as (delete from events where issue_key = $1)
			delete from issues where key = $1
		`, k1))
		if err != nil {
			t.Fatalf("fill: %v", err)
		}
		if written != 1 {
			t.Fatalf("fill wrote %d rows, want the 1 of %s", written, k2)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("an issue held while its newest range is written keeps the newest id", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1 := seedIssue(t, ctx, s, 1)
		insertEvent(t, ctx, s, k1, 1, nil)
		insertEvent(t, ctx, s, k1, 2, nil)
		unfillLastEventIDs(t, ctx, s, k1)

		holderTx, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		if _, err := holderTx.Exec(ctx, `select key from issues where key = $1 for no key update`, k1); err != nil {
			t.Fatalf("lock %s: %v", k1, err)
		}
		reads := 0
		fill := issueLastEventIDFill{
			events:      1,
			batch:       10,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   5 * time.Second,
		}
		if _, err := fill.run(ctx, traced(t, s, func(sql string) {
			if !readsNewest(sql) {
				return
			}
			if reads++; reads == 2 {
				if err := holderTx.Rollback(ctx); err != nil {
					t.Errorf("release holder tx: %v", err)
				}
			}
		})); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if reads != 2 {
			t.Fatalf("the fill read %d ranges, want the 2 of one event each", reads)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("a fill stopped after its first write keeps that row and the next one writes the rest", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		var keys []string
		for number := 1; number <= 3; number++ {
			keys = append(keys, seedIssue(t, ctx, s, number))
			insertEvent(t, ctx, s, keys[number-1], 1, nil)
		}
		unfillLastEventIDs(t, ctx, s, keys...)

		stopped, stop := context.WithCancel(ctx)
		defer stop()
		written, err := (issueLastEventIDFill{
			events:    1,
			batch:     1,
			waitBound: 5 * time.Second,
			hooks:     issueLastEventIDFillHooks{afterBatch: func(int64) { stop() }},
		}).run(stopped, s)
		if !errors.Is(err, context.Canceled) || written != 1 {
			t.Fatalf("the stopped fill wrote %d rows and ended with %v, want 1 and its context's end", written, err)
		}
		written, err = s.FillIssueLastEventIDs(ctx)
		if err != nil {
			t.Fatalf("the next fill: %v", err)
		}
		if written != 2 {
			t.Fatalf("the next fill wrote %d rows, want the 2 left", written)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("a fill with nothing to write asks once and reads no range", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		seedIssue(t, ctx, s, 0)
		insertEvent(t, ctx, s, seedIssue(t, ctx, s, 1), 1, nil)

		var statements []string
		written, err := traced(t, s, func(sql string) { statements = append(statements, sql) }).FillIssueLastEventIDs(ctx)
		if err != nil {
			t.Fatalf("fill: %v", err)
		}
		if written != 0 || len(statements) != 1 {
			t.Fatalf("the fill wrote %d rows in %d statements, want 0 in 1:\n%s", written, len(statements), strings.Join(statements, "\n"))
		}
	})
}

// statementEnd is a pgx tracer that calls itself with the text of each statement as it ends.
type statementEnd func(sql string)

type statementEndText struct{}

func (s statementEnd) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementEndText{}, data.SQL)
}

func (s statementEnd) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(statementEndText{}).(string); ok {
		s(sql)
	}
}
