package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The two migrations of issue_last_event: the table and the triggers on events that keep it. Its
// rows of the events stored before them are the boot fill's (FillIssueLastEventIDs), which keeps no
// progress row.
var issueLastEventMigrations = []string{
	"20261203094524_issue_last_event",
	"20261203094525_events_issue_last_event",
}

// TestTheLastEventIDFillLeavesNoIssueWithAnEventUnfilled holds store.FillIssueLastEventIDs and
// the insert trigger's unfilled-row path to their contract: every issue with an event ends with a
// row of issue_last_event at its largest event id and its own project, an issue with no event has
// no row, a locked issue is never skipped for good, an issue held past the wait bound fails the
// fill, a batch that a copy write of issue_resolved refuses with 40001 runs again and ends with the
// rows a fill that met no refusal writes, and a second fill changes nothing. Each issue's copy of
// last_event_id on issue_resolved (issue_last_event_issue_resolved, migration 20261210120002) ends
// equal to its row of issue_last_event.
//
// To stage rows "written before the migration" on a migrated test database, the test inserts the
// issue and its events and then deletes the issue's row of issue_last_event directly rather than
// disabling triggers. That produces the exact state a deployment holds right after the table and
// trigger migrations commit and before the boot fill runs, while keeping the live trigger enabled
// for subsequent writes (such as the post-trigger COPY of a lower event id).
func TestTheLastEventIDFillLeavesNoIssueWithAnEventUnfilled(t *testing.T) {
	t.Parallel()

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
		seedLastEventProject(t, ctx, s)

		noEvent := seedLastEventIssue(t, ctx, s, 0, "todo")
		var filledKeys []string
		for i := 1; i <= 4; i++ {
			k := seedLastEventIssue(t, ctx, s, i, "todo")
			insertLastEventEvent(t, ctx, s, k, 1, nil)
			filledKeys = append(filledKeys, k)
		}
		unfillLastEventIDs(t, ctx, s, filledKeys...)

		holderTx := beginHolder(t, ctx, s)
		lockIssue(t, ctx, holderTx, filledKeys[0])

		var releaseOnce sync.Once
		var releaseErr error
		fill := issueLastEventIDFill{
			batch:       2,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   5 * time.Second,
			afterBatch: func(written int64) {
				releaseOnce.Do(func() {
					releaseErr = holderTx.Rollback(ctx)
				})
			},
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
		requireEveryIssueMatchesItsEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("last unfilled row held locked across an otherwise empty pass", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedLastEventProject(t, ctx, s)

		noEvent := seedLastEventIssue(t, ctx, s, 0, "todo")
		k1 := seedLastEventIssue(t, ctx, s, 1, "todo")
		k2 := seedLastEventIssue(t, ctx, s, 2, "todo")
		insertLastEventEvent(t, ctx, s, k1, 1, nil)
		insertLastEventEvent(t, ctx, s, k2, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		holderTx := beginHolder(t, ctx, s)
		lockIssue(t, ctx, holderTx, k2)

		emptyPasses := make(chan int64, 4)
		type fillResult struct {
			written int64
			err     error
		}
		done := make(chan fillResult, 1)
		go func() {
			fill := issueLastEventIDFill{
				batch:       10,
				initialWait: 10 * time.Millisecond,
				maxWait:     20 * time.Millisecond,
				waitBound:   5 * time.Second,
				afterEmpty: func(remaining int64) {
					select {
					case emptyPasses <- remaining:
					default:
					}
				},
			}
			written, err := fill.run(ctx, s)
			done <- fillResult{written: written, err: err}
		}()

		// Observe two empty passes while k2 is still locked, proving the fill counted the
		// remaining row, waited, and did not return early.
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
		requireEveryIssueMatchesItsEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("row held past the bound fails the fill", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedLastEventProject(t, ctx, s)

		k1 := seedLastEventIssue(t, ctx, s, 1, "todo")
		insertLastEventEvent(t, ctx, s, k1, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1)

		holderTx := beginHolder(t, ctx, s)
		lockIssue(t, ctx, holderTx, k1)

		fill := issueLastEventIDFill{
			batch:       10,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   60 * time.Millisecond,
		}
		_, err := fill.run(ctx, s)
		if err == nil {
			t.Fatal("fill succeeded while an unfilled issue row stayed locked past the bound; want an error")
		}
		if !strings.Contains(err.Error(), "issue_last_event") {
			t.Fatalf("fill error = %q, want it to name issue_last_event", err.Error())
		}
	})

	// The batch holds two issues, PA-1 and PA-2, whose rows of issue_last_event it inserts in that
	// order, so issue_last_event_issue_resolved copies PA-1's id first at the batch's commit, which
	// may wait, and PA-2's second, which waits for no one. A transaction holds PA-2's row of
	// issue_resolved, as a marked reparent's recompute holds its rows, so the batch's commit refuses
	// with 40001 and writes nothing; the hook then ends the holder, and the batch runs again and
	// commits. Were PA-2's copy the batch's first, issue_last_event_issue_resolved would wait for the
	// holder: the test then sees the fill's backend wait on a lock of issue_resolved, ends the holder
	// so nothing hangs, and fails. The negative control is a fill with no retry (`return written,
	// err`): the refused batch would end the fill with the 40001.
	t.Run("a batch refused with 40001 runs again and writes the rows of an unrefused fill", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedLastEventProject(t, ctx, s)
		k1 := seedLastEventIssue(t, ctx, s, 1, "todo")
		k2 := seedLastEventIssue(t, ctx, s, 2, "todo")
		insertLastEventEvent(t, ctx, s, k1, 1, nil)
		insertLastEventEvent(t, ctx, s, k2, 1, nil)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		holderTx := beginHolder(t, ctx, s)
		if _, err := holderTx.Exec(ctx, `select 1 from issue_resolved where issue_key = $1 for no key update`, k2); err != nil {
			t.Fatalf("hold %s's row of issue_resolved: %v", k2, err)
		}
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() { _ = holderTx.Rollback(context.Background()) })
		}
		refused := make(chan error, 4)
		type fillResult struct {
			written int64
			err     error
		}
		done := make(chan fillResult, 1)
		go func() {
			fill := issueLastEventIDFill{
				batch:       10,
				initialWait: 10 * time.Millisecond,
				maxWait:     20 * time.Millisecond,
				waitBound:   5 * time.Second,
				afterRefused: func(err error) {
					select {
					case refused <- err:
					default:
					}
					release()
				},
			}
			written, err := fill.run(ctx, s)
			done <- fillResult{written: written, err: err}
		}()
		var refusal error
		testwait.Until(t, "the fill's batch to be refused, or its backend to wait on issue_resolved", func() (string, bool) {
			select {
			case refusal = <-refused:
				return "refused", true
			default:
			}
			// Only the fill and the holder run in this test's database, and the holder waits on
			// nothing, so a backend of it that waits on a lock is the fill's. The wait is read from
			// pg_locks (lockwaittest.Waiting), which holds the request for the whole wait.
			var waiting bool
			if err := s.Pool.QueryRow(ctx, `
				select exists (
					select from pg_stat_activity a
					where a.datname = current_database() and a.`+lockwaittest.Waiting+`
				)`).Scan(&waiting); err != nil {
				t.Fatalf("read the lock waits of the test's database: %v", err)
			}
			if waiting {
				release()
				t.Fatalf("the fill waited on %s's row of issue_resolved, its batch's first copy write, rather than meet it after PA-1's", k2)
			}
			return "neither", false
		})
		var pgErr *pgconn.PgError
		if !errors.As(refusal, &pgErr) || pgErr.Code != "40001" || pgErr.Message != IssueResolvedCopyRefusal {
			t.Fatalf("the batch was refused with %v, want 40001 %q", refusal, IssueResolvedCopyRefusal)
		}
		res := testwait.Receive(t, "the fill to end after the refused batch ran again", done)
		if res.err != nil || res.written != 2 {
			t.Fatalf("fill = %d, %v, want 2 rows, nil", res.written, res.err)
		}
		requireEveryIssueMatchesItsEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("events before the migration with ids out of seq order", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedLastEventProject(t, ctx, s)

		k1 := seedLastEventIssue(t, ctx, s, 1, "todo")
		id100 := int64(100)
		id90 := int64(90)
		insertLastEventEvent(t, ctx, s, k1, 1, &id100)
		insertLastEventEvent(t, ctx, s, k1, 2, &id90)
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
		requireEveryIssueMatchesItsEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("event 100 before trigger and COPY of event 90 after trigger before fill", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedLastEventProject(t, ctx, s)

		k1 := seedLastEventIssue(t, ctx, s, 1, "todo")
		id100 := int64(100)
		insertLastEventEvent(t, ctx, s, k1, 1, &id100)
		unfillLastEventIDs(t, ctx, s, k1)

		// Now the trigger is live and the fill has not reached k1 yet: COPY event (seq=2, id=90).
		// The trigger must count existing event 100 alongside 90 and write 100, not 90.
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
		requireEveryIssueMatchesItsEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})

	t.Run("append during the fill keeps its new id", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedLastEventProject(t, ctx, s)

		k1 := seedLastEventIssue(t, ctx, s, 1, "todo")
		k2 := seedLastEventIssue(t, ctx, s, 2, "todo")
		k3 := seedLastEventIssue(t, ctx, s, 3, "todo")
		id10, id20, id30 := int64(10), int64(20), int64(30)
		insertLastEventEvent(t, ctx, s, k1, 1, &id10)
		insertLastEventEvent(t, ctx, s, k2, 1, &id20)
		insertLastEventEvent(t, ctx, s, k3, 1, &id30)
		if _, err := s.Pool.Exec(ctx, `select setval('events_id_seq', 400)`); err != nil {
			t.Fatalf("advance events_id_seq: %v", err)
		}
		unfillLastEventIDs(t, ctx, s, k1, k2, k3)

		// Lock k3 while the fill starts so batch 1 fills k1 or k2; after batch 1 commits, append
		// a new event to k3 inside the holder tx and to whichever of k1/k2 is still unfilled, so
		// the fill meets both an already-advanced row and a freshly released appended row.
		holderTx := beginHolder(t, ctx, s)
		lockIssue(t, ctx, holderTx, k3)

		var once sync.Once
		var appendErr error
		var appendedK3 int64
		var appendedOtherKey string
		var appendedOtherID int64

		fill := issueLastEventIDFill{
			batch:       1,
			initialWait: 10 * time.Millisecond,
			maxWait:     20 * time.Millisecond,
			waitBound:   5 * time.Second,
			afterBatch: func(written int64) {
				once.Do(func() {
					// Append to k3 inside holderTx and commit it.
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
					// Find whichever of k1/k2 still has no row and append to it directly.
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
			},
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
		requireEveryIssueMatchesItsEvents(t, ctx, s)
		assertSecondFillNoOp(t, ctx, s)
	})
}

// TestTheLastEventIDFillFillsADatabaseUpgradedFromTheBaseBuild holds the migrations of
// issue_last_event and the boot fill to the data a deployment of the build before them holds: a
// database migrated without them (nor the copies on issue_resolved, whose writer of last_event_id
// is a trigger on issue_last_event) takes issues, some with events whose ids run against their
// sequence, one whose newest event is gone and one with none, written as that build writes them,
// with no table to keep; after the migrations no row is filled, and the fill then writes every row,
// each issue's newest event id with its project.
func TestTheLastEventIDFillFillsADatabaseUpgradedFromTheBaseBuild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openEmptyTestStore(t)
	if err := s.migrate(ctx, migrationsWithout(t, append(slices.Clone(issueLastEventMigrations), storedSortValueMigrations...)...)); err != nil {
		t.Fatalf("migrate to the base build: %v", err)
	}
	seedLastEventProject(t, ctx, s)
	statuses := []string{"todo", "in_progress", "triage", "backlog"}
	for number := 1; number <= 7; number++ {
		key := seedLastEventIssue(t, ctx, s, number, statuses[number%len(statuses)])
		if number == 7 {
			continue // an issue with no event
		}
		for seq := 1; seq <= number; seq++ {
			// Ids that fall as the sequence rises on even issues, so the newest event is not the
			// last one by seq.
			id := int64(1000*number + seq)
			if number%2 == 0 {
				id = int64(1000*number + 100 - seq)
			}
			insertLastEventEvent(t, ctx, s, key, seq, &id)
		}
	}
	if _, err := s.Pool.Exec(ctx, `delete from events where id = (select max(id) from events where issue_key = 'PA-3')`); err != nil {
		t.Fatalf("delete PA-3's newest event at the base build: %v", err)
	}
	if err := s.migrate(ctx, migrationFiles); err != nil {
		t.Fatalf("migrate to this build: %v", err)
	}
	var rows int
	if err := s.Pool.QueryRow(ctx, `select count(*) from issue_last_event`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("issue_last_event holds %d rows (%v) before the fill, want 0: no migration fills it", rows, err)
	}
	written, err := s.FillIssueLastEventIDs(ctx)
	if err != nil || written != 6 {
		t.Fatalf("FillIssueLastEventIDs = %d, %v, want 6 rows, nil", written, err)
	}
	requireEveryIssueMatchesItsEvents(t, ctx, s)
}

// seedLastEventProject seeds the project PA the fill's tests write their issues in.
func seedLastEventProject(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		values ('PA', 'Project A', 'alice')
	`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
}

// seedLastEventIssue seeds the issue PA-<number> in status, with no event, and answers its key.
func seedLastEventIssue(t *testing.T, ctx context.Context, s *Store, number int, status string) string {
	t.Helper()
	key := fmt.Sprintf("PA-%d", number)
	if _, err := s.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, status)
		values ($1, 'PA', $2, $3, '{"kind":"user","id":"alice"}', $4, $5)
	`, key, number, fmt.Sprintf("Issue %d", number), fmt.Sprintf("r%04d", number), status); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
	return key
}

// insertLastEventEvent inserts an event of issueKey at seq, with the id id names where it is not
// nil, and answers its id.
func insertLastEventEvent(t *testing.T, ctx context.Context, s *Store, issueKey string, seq int, id *int64) int64 {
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
		return got
	}
	if err := s.Pool.QueryRow(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, $2, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)
		returning id
	`, issueKey, seq).Scan(&got); err != nil {
		t.Fatalf("insert event on %s: %v", issueKey, err)
	}
	return got
}

// requireEveryIssueMatchesItsEvents holds issue_last_event to its contract over every issue: its
// row's last_event_id is the largest id of its events and its project key the issue's, and it has
// no row where it has no event. Where the database holds issue_resolved's copies (20261210120000),
// each issue's copy of last_event_id equals its row's, null where it has none.
func requireEveryIssueMatchesItsEvents(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	var copies bool
	if err := s.Pool.QueryRow(ctx, `
		select exists (select from information_schema.columns
		               where table_name = 'issue_resolved' and column_name = 'last_event_id')`).Scan(&copies); err != nil {
		t.Fatalf("read whether issue_resolved holds last_event_id: %v", err)
	}
	copied := `null::bigint`
	if copies {
		copied = `(select r.last_event_id from issue_resolved r where r.issue_key = i.key)`
	}
	rows, err := s.Pool.Query(ctx, `
		select i.key, l.last_event_id,
		       (select max(e.id) from events e where e.issue_key = i.key) as want_id,
		       l.key is null or l.project_key = i.project_key as fields_hold,
		       `+copied+` as copied
		from issues i
		left join issue_last_event l on l.key = i.key
		order by i.key
	`)
	if err != nil {
		t.Fatalf("compare issue_last_event with events: %v", err)
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var key string
		var got, want, copy *int64
		var fieldsHold bool
		if err := rows.Scan(&key, &got, &want, &fieldsHold, &copy); err != nil {
			t.Fatalf("scan comparison row: %v", err)
		}
		checked++
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("issue %s: last_event_id = %v, want %v", key, got, want)
		}
		if !fieldsHold {
			t.Fatalf("issue %s: its row of issue_last_event names another project than the issue's", key)
		}
		if copies && ((copy == nil) != (got == nil) || (copy != nil && *copy != *got)) {
			t.Fatalf("issue %s: issue_resolved's copy of last_event_id = %v, want its row's %v", key, copy, got)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate comparison rows: %v", err)
	}
	if checked == 0 {
		t.Fatal("checked no issue")
	}
}

// beginHolder begins a transaction on a connection of its own, rolled back when the test ends.
func beginHolder(t *testing.T, ctx context.Context, s *Store) pgx.Tx {
	t.Helper()
	tx, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatalf("begin holder tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// lockIssue locks key's issues row in tx as an append's write phase holds it.
func lockIssue(t *testing.T, ctx context.Context, tx pgx.Tx, key string) {
	t.Helper()
	var locked string
	if err := tx.QueryRow(ctx, `select key from issues where key = $1 for no key update`, key).Scan(&locked); err != nil {
		t.Fatalf("lock %s: %v", key, err)
	}
}
