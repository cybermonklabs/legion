package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueSessionsTriggersMigration = 20261204124951

const (
	mainIssueSessionsSQL = `select issue_key, actor->>'id', min(created_at) from events where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null group by 1, 2`
	issueSessionsSQL     = `select issue_key, session_id, first_at from issue_sessions`
	rowTriggersImmediate = `set constraints events_issue_sessions_inserted, events_issue_sessions_updated, events_issue_sessions_deleted immediate`
	lockTableAttempt     = `lock table issue_sessions in exclusive mode nowait`
)

type sqlRunner interface {
	rowsQueryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type findings []string

func (f *findings) addf(format string, args ...any) { *f = append(*f, fmt.Sprintf(format, args...)) }

func (f findings) has(prefix string) bool {
	for _, line := range f {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func (f findings) String() string { return strings.Join(f, "; ") }

func requireControlFails(t *testing.T, name string, found findings, want ...string) {
	t.Helper()
	if len(found) == 0 {
		t.Errorf("control %q passed every check, so the checks cannot tell it from the real code", name)
		return
	}
	for _, prefix := range want {
		if !found.has(prefix) {
			t.Errorf("control %q fails the checks %q, but not the one that starts %q", name, found, prefix)
		}
	}
	t.Logf("control %q fails the checks, as it must: %s", name, found)
}

func requireControlSpares(t *testing.T, name string, found findings, spared ...string) {
	t.Helper()
	for _, prefix := range spared {
		if found.has(prefix) {
			t.Errorf("control %q fails the checks %q, including the one that starts %q, which its defect must not fail", name, found, prefix)
		}
	}
}

func mustExec(t *testing.T, ctx context.Context, q sqlRunner, what, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func sessionActor(id string) string { return fmt.Sprintf(`{"kind":"session","id":%q}`, id) }

const personActor = `{"kind":"user","id":"alice"}`

func seedIssues(t *testing.T, ctx context.Context, q sqlRunner, project string, count int) []string {
	t.Helper()
	mustExec(t, ctx, q, "seed project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	keys := make([]string, count)
	for i := range keys {
		keys[i] = fmt.Sprintf("%s-%d", project, i+1)
		mustExec(t, ctx, q, "seed issue "+keys[i], `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', $4)`,
			keys[i], project, i+1, fmt.Sprintf("r%04d", i+1))
	}
	return keys
}

func insertEvent(ctx context.Context, q sqlRunner, issue string, seq int, actor string, at time.Time) error {
	_, err := q.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)`, issue, seq, actor, at)
	return err
}

func mustInsertEvent(t *testing.T, ctx context.Context, q sqlRunner, issue string, seq int, actor string, at time.Time) {
	t.Helper()
	if err := insertEvent(ctx, q, issue, seq, actor, at); err != nil {
		t.Fatalf("insert event %d of %s: %v", seq, issue, err)
	}
}

func insertProjectEvent(ctx context.Context, q sqlRunner, project string, seq int, actor string, at time.Time) error {
	_, err := q.Exec(ctx, `
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)`, project, seq, actor, at)
	return err
}

func pairsDiff(t *testing.T, ctx context.Context, q sqlRunner) string {
	t.Helper()
	return diffMultiset(scanRoleEvents(t, ctx, q, issueSessionsSQL), scanRoleEvents(t, ctx, q, mainIssueSessionsSQL), compareRoleEventRow)
}

func pairAt(ctx context.Context, q sqlRunner, issue, session string) (time.Time, bool, error) {
	var at time.Time
	err := q.QueryRow(ctx, `select first_at from issue_sessions where issue_key = $1 and session_id = $2`, issue, session).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return at.UTC(), true, nil
}

func countOf(t *testing.T, ctx context.Context, q sqlRunner, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := q.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("count (%s): %v", normalizedSQL(sql), err)
	}
	return n
}

type tableCounters struct {
	seqScan, idxScan, idxTupFetch, inserted, updated, deleted int64
}

func (c tableCounters) minus(o tableCounters) tableCounters {
	return tableCounters{
		seqScan: c.seqScan - o.seqScan, idxScan: c.idxScan - o.idxScan, idxTupFetch: c.idxTupFetch - o.idxTupFetch,
		inserted: c.inserted - o.inserted, updated: c.updated - o.updated, deleted: c.deleted - o.deleted,
	}
}

func (c tableCounters) writes() int64 { return c.inserted + c.updated + c.deleted }

func (c tableCounters) String() string {
	return fmt.Sprintf("seq_scan=%d idx_scan=%d idx_tup_fetch=%d n_tup_ins=%d n_tup_upd=%d n_tup_del=%d",
		c.seqScan, c.idxScan, c.idxTupFetch, c.inserted, c.updated, c.deleted)
}

func readTableCounters(ctx context.Context, tx pgx.Tx) (tableCounters, error) {
	var c tableCounters
	err := tx.QueryRow(ctx, `
		select coalesce(seq_scan, 0), coalesce(idx_scan, 0), coalesce(idx_tup_fetch, 0),
		       coalesce(n_tup_ins, 0), coalesce(n_tup_upd, 0), coalesce(n_tup_del, 0)
		  from pg_stat_xact_user_tables
		 where schemaname = 'public' and relname = 'issue_sessions'`).
		Scan(&c.seqScan, &c.idxScan, &c.idxTupFetch, &c.inserted, &c.updated, &c.deleted)
	if err != nil {
		return tableCounters{}, fmt.Errorf("read the counters of issue_sessions: %w", err)
	}
	return c, nil
}

const (
	guardedUpsert = `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < public.issue_sessions.first_at;`
	updateSpy = `perform set_config('test.upd_entered', (coalesce(nullif(current_setting('test.upd_entered', true), ''), '0')::int + 1)::text, true);`
)

func insertFunction(declare, body string) string {
	return "create or replace function events_issue_sessions_inserted() returns trigger language plpgsql as $$\n" +
		declare + "\nbegin\n" + body + "\nreturn null;\nend;\n$$"
}

func updateFunction(body string) string {
	return "create or replace function events_issue_sessions_updated() returns trigger language plpgsql as $$\nbegin\n" +
		updateSpy + "\n" + body + "\nreturn null;\nend;\n$$"
}

func insertPath(t *testing.T, ctx context.Context, db *store.Store, replaceFunction string) findings {
	t.Helper()
	var found findings
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the insert path's transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	if replaceFunction != "" {
		mustExec(t, ctx, tx, "replace the insert trigger's function", replaceFunction)
	}
	mustExec(t, ctx, tx, "set the row triggers immediate", rowTriggersImmediate)
	last, err := readTableCounters(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	step := func(label string, write func() error) (tableCounters, bool) {
		t.Helper()
		if err := write(); err != nil {
			found.addf("%s: %v", label, err)
			return tableCounters{}, false
		}
		now, err := readTableCounters(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		delta := now.minus(last)
		last = now
		return delta, true
	}

	const issue, session = "TRG-1", "s1"
	delta, ok := step("first event", func() error { return insertEvent(ctx, tx, issue, 1, sessionActor(session), after(10)) })
	if !ok {
		return found
	}
	if delta.seqScan != 0 || delta.idxScan != 1 || delta.idxTupFetch != 0 || delta.inserted != 1 || delta.updated != 0 || delta.deleted != 0 {
		found.addf("first event: %s, want no sequential scan, one index scan that fetches no row, and one row inserted", delta)
	}

	delta, ok = step("session event with no issue_key", func() error { return insertProjectEvent(ctx, tx, "TRG", 1, sessionActor(session), after(8)) })
	if !ok {
		return found
	}
	if delta != (tableCounters{}) {
		found.addf("session event with no issue_key: %s, want every counter unchanged", delta)
	}

	delta, ok = step("later event", func() error { return insertEvent(ctx, tx, issue, 2, sessionActor(session), after(11)) })
	if !ok {
		return found
	}
	if delta.seqScan != 0 || delta.idxScan > 1 || delta.idxTupFetch > 1 || delta.writes() != 0 {
		found.addf("later event: %s, want no sequential scan, at most one row fetched through the key, and no row inserted, updated or deleted", delta)
	}

	delta, ok = step("older event", func() error { return insertEvent(ctx, tx, issue, 3, sessionActor(session), after(9)) })
	if !ok {
		return found
	}
	if delta.seqScan != 0 || delta.idxScan != 1 || delta.idxTupFetch != 1 || delta.inserted != 0 || delta.updated != 1 || delta.deleted != 0 {
		found.addf("older event: %s, want no sequential scan, exactly one row fetched through the key, and exactly one row updated", delta)
	}

	at, present, err := pairAt(ctx, tx, issue, session)
	if err != nil {
		t.Fatal(err)
	}
	if !present || !at.Equal(after(9)) {
		found.addf("answer: the pair's row is %v (present %t), want %v, the oldest event's time", at, present, after(9))
	}
	if diff := pairsDiff(t, ctx, tx); diff != "" {
		found.addf("answer: issue_sessions differs from main's group by: %s", diff)
	}
	return found
}

func tracedBatchStatements(t *testing.T, tracer *metricsStatementTracer) (first, next tracedStatement) {
	t.Helper()
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	var haveFirst, haveNext bool
	for _, stmt := range tracer.statements {
		if !strings.HasPrefix(normalizedSQL(stmt.sql), "with batch as materialized") {
			continue
		}
		switch {
		case len(stmt.args) == 1 && !haveFirst:
			first, haveFirst = stmt, true
		case len(stmt.args) == 3 && !haveNext:
			next, haveNext = stmt, true
		}
	}
	if !haveFirst || !haveNext {
		t.Fatalf("the traced fill sent a first batch statement: %t, and a later one: %t, among %d statements; want both", haveFirst, haveNext, len(tracer.statements))
	}
	return first, next
}

type fillStatements struct{ first, next tracedStatement }

func recordFill(t *testing.T, ctx context.Context, db *store.Store) fillStatements {
	t.Helper()
	tracer := &metricsStatementTracer{}
	traced := storetest.TracedStore(t, db, tracer)
	traced.IssueSessionsFillRows = db.IssueSessionsFillRows
	if _, err := traced.FillIssueSessions(ctx); err != nil {
		t.Fatalf("fill issue_sessions on a traced pool: %v", err)
	}
	first, next := tracedBatchStatements(t, tracer)
	return fillStatements{first: first, next: next}
}

func oweTheFill(t *testing.T, ctx context.Context, pool *store.Pool, clearPairs bool) {
	t.Helper()
	if clearPairs {
		mustExec(t, ctx, pool, "clear the pairs before the fill", `delete from issue_sessions`)
	}
	mustExec(t, ctx, pool, "owe the fill", `insert into issue_sessions_fill (singleton) select true `+fillRowCondition)
}

func writeBeforeTheTrigger(t *testing.T, ctx context.Context, pool *store.Pool, write func()) {
	t.Helper()
	mustExec(t, ctx, pool, "disable the insert trigger for pre-trigger history", `alter table events disable trigger `+insertTrigger)
	write()
	mustExec(t, ctx, pool, "enable the insert trigger", `alter table events enable trigger `+insertTrigger)
	oweTheFill(t, ctx, pool, false)
}

var recordedFillOnce sync.Once
var recordedFillStatements fillStatements

func recordedFill(t *testing.T, ctx context.Context) fillStatements {
	t.Helper()
	recordedFillOnce.Do(func() {
		db := storetest.Open(t)
		keys := seedIssues(t, ctx, db.Pool, "REC", 1)
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(1))
		mustInsertEvent(t, ctx, db.Pool, keys[0], 2, sessionActor("s2"), after(2))
		oweTheFill(t, ctx, db.Pool, true)
		db.IssueSessionsFillRows = 1
		recordedFillStatements = recordFill(t, ctx, db)
	})
	return recordedFillStatements
}

var fillUpsert = regexp.MustCompile(`(?s)do update\s+set first_at = excluded\.first_at\s+where excluded\.first_at < issue_sessions\.first_at`)

func (s fillStatements) withUpsert(t *testing.T, replacement string) fillStatements {
	t.Helper()
	mutate := func(stmt tracedStatement) tracedStatement {
		if n := len(fillUpsert.FindAllString(stmt.sql, -1)); n != 1 {
			t.Fatalf("a fill statement holds the insert trigger's guarded upsert %d times, want once, so the control cannot rewrite it:\n%s", n, stmt.sql)
		}
		return tracedStatement{sql: fillUpsert.ReplaceAllLiteralString(stmt.sql, replacement), args: stmt.args}
	}
	return fillStatements{first: mutate(s.first), next: mutate(s.next)}
}

var errTableLocked = errors.New("the table lock is held")

type controlFill struct {
	statements            fillStatements
	rows                  int
	oneTransaction        bool
	shareLockBeforeCursor bool
	returnWhenLocked      bool
}

func (c controlFill) run(ctx context.Context, pool *store.Pool) error {
	if c.oneTransaction {
		return c.inOneTransaction(ctx, pool)
	}
	for {
		finished, err := c.batch(ctx, pool)
		switch {
		case errors.Is(err, errTableLocked):
			if c.returnWhenLocked {
				return nil
			}
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		case err != nil:
			return err
		case finished:
			return nil
		}
	}
}

func (c controlFill) inOneTransaction(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, lock := range []string{`lock table events in access share mode`, `lock table issue_sessions in exclusive mode`} {
		if _, err := tx.Exec(ctx, lock); err != nil {
			return err
		}
	}
	for {
		finished, err := c.work(ctx, tx)
		if err != nil {
			return err
		}
		if finished {
			return tx.Commit(ctx)
		}
	}
}

func (c controlFill) batch(ctx context.Context, pool *store.Pool) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	for _, lock := range []string{`lock table events in access share mode nowait`, lockTableAttempt} {
		if _, err := tx.Exec(ctx, lock); err != nil {
			if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				return false, errTableLocked
			}
			return false, err
		}
	}
	finished, err := c.work(ctx, tx)
	if err != nil {
		return false, err
	}
	return finished, tx.Commit(ctx)
}

func (c controlFill) work(ctx context.Context, tx pgx.Tx) (bool, error) {
	var cursorIssue *string
	var cursorSeq *int32
	if err := tx.QueryRow(ctx, `select issue_key, seq from issue_sessions_fill`).Scan(&cursorIssue, &cursorSeq); errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	var written int64
	var lastIssue *string
	var lastSeq *int32
	var err error
	if cursorIssue == nil {
		err = tx.QueryRow(ctx, c.statements.first.sql, c.rows).Scan(&written, &lastIssue, &lastSeq)
	} else {
		err = tx.QueryRow(ctx, c.statements.next.sql, *cursorIssue, *cursorSeq, c.rows).Scan(&written, &lastIssue, &lastSeq)
	}
	if err != nil {
		return false, err
	}
	if c.shareLockBeforeCursor {
		if _, err := tx.Exec(ctx, `lock table events in share mode`); err != nil {
			return false, err
		}
	}
	if lastIssue == nil {
		_, err = tx.Exec(ctx, `delete from issue_sessions_fill`)
		return true, err
	}
	_, err = tx.Exec(ctx, `update issue_sessions_fill set issue_key = $1, seq = $2`, *lastIssue, *lastSeq)
	return false, err
}

func realFill(ctx context.Context, db *store.Store) error {
	_, err := db.FillIssueSessions(ctx)
	return err
}

func controlledFill(c controlFill) func(ctx context.Context, db *store.Store) error {
	return func(ctx context.Context, db *store.Store) error {
		fill := c
		fill.rows = db.IssueSessionsFillRows
		return fill.run(ctx, db.Pool)
	}
}

func beforeTheFill(t *testing.T, replaceFunction string, fill func(ctx context.Context, db *store.Store) error) findings {
	t.Helper()
	ctx := testwait.Context(t)
	var found findings
	db := storetest.Open(t)
	keys := seedIssues(t, ctx, db.Pool, "BEF", 1)
	issue, session := keys[0], "s1"
	writeBeforeTheTrigger(t, ctx, db.Pool, func() {
		mustInsertEvent(t, ctx, db.Pool, issue, 1, sessionActor(session), after(9))
	})
	if replaceFunction != "" {
		mustExec(t, ctx, db.Pool, "replace the insert trigger's function", replaceFunction)
	}

	write := func(label string, seq int, at time.Time) tableCounters {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", label, err)
		}
		defer tx.Rollback(context.Background())
		mustExec(t, ctx, tx, "set the row triggers immediate", rowTriggersImmediate)
		before, err := readTableCounters(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		mustInsertEvent(t, ctx, tx, issue, seq, sessionActor(session), at)
		finish, err := readTableCounters(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", label, err)
		}
		return finish.minus(before)
	}

	delta := write("the event at 11:00", 2, after(11))
	if delta.seqScan != 0 || delta.idxTupFetch > 1 || delta.writes() > 1 {
		found.addf("event before the fill: %s, want no sequential scan, at most one row fetched and at most one row written", delta)
	}
	if at, present, err := pairAt(ctx, db.Pool, issue, session); err != nil {
		t.Fatal(err)
	} else if !present || !at.Equal(after(11)) {
		found.addf("event before the fill: the row is %v (present %t), want 11:00, the one event the table has seen", at, present)
	}

	if err := fill(ctx, db); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if at, present, err := pairAt(ctx, db.Pool, issue, session); err != nil {
		t.Fatal(err)
	} else if !present || !at.Equal(after(9)) {
		found.addf("fill: the row is %v (present %t), want 09:00, main's first time", at, present)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("fill: issue_sessions differs from main's group by: %s", diff)
	}

	delta = write("the event at 12:00", 3, after(12))
	if delta.seqScan != 0 || delta.idxTupFetch != 1 || delta.writes() != 0 {
		found.addf("event after the fill: %s, want no sequential scan, one row fetched and none written", delta)
	}
	return found
}

func guardAcrossBatches(t *testing.T, fill func(ctx context.Context, db *store.Store) error) findings {
	t.Helper()
	ctx := testwait.Context(t)
	var found findings
	db := storetest.Open(t)
	keys := seedIssues(t, ctx, db.Pool, "GRD", 1)
	writeBeforeTheTrigger(t, ctx, db.Pool, func() {
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(8))
		mustInsertEvent(t, ctx, db.Pool, keys[0], 2, sessionActor("s1"), after(12))
	})
	db.IssueSessionsFillRows = 1
	if err := fill(ctx, db); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if at, present, err := pairAt(ctx, db.Pool, keys[0], "s1"); err != nil {
		t.Fatal(err)
	} else if !present || !at.Equal(after(8)) {
		found.addf("fill: the row is %v (present %t), want 08:00 after a final batch that reads only the 12:00 event", at, present)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("fill: issue_sessions differs from main's group by: %s", diff)
	}
	return found
}

func updateSteps(t *testing.T, ctx context.Context, db *store.Store, spied bool, ddl ...string) findings {
	t.Helper()
	var found findings
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the update steps' transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range ddl {
		mustExec(t, ctx, tx, "replace the update trigger", statement)
	}
	mustExec(t, ctx, tx, "set the row triggers immediate", rowTriggersImmediate)
	entered := func() int {
		t.Helper()
		return countOf(t, ctx, tx, `select coalesce(nullif(current_setting('test.upd_entered', true), ''), '0')::int`)
	}
	last, err := readTableCounters(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	enteredBefore := entered()
	for _, update := range []struct {
		what, set     string
		touchesNoPair bool
	}{
		{"a payload-only update", `payload = '{"edited":true}'::jsonb`, true},
		{"a no-op update", `actor = actor`, true},
		{"a real update", `created_at = created_at + interval '1 second'`, false},
	} {
		if _, err := tx.Exec(ctx, `update events set `+update.set+` where issue_key = 'UPD-1' and seq = 1`); err != nil {
			found.addf("update (%s): %v", update.what, err)
			return found
		}
		now, err := readTableCounters(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		entries := entered() - enteredBefore
		delta := now.minus(last)
		last, enteredBefore = now, enteredBefore+entries
		switch {
		case update.touchesNoPair:
			if delta != (tableCounters{}) {
				found.addf("counters on %s: %s, want every counter unchanged", update.what, delta)
			}
			if spied && entries != 0 {
				found.addf("entry on %s: the function was entered %d times, want 0", update.what, entries)
			}
		case spied:
			if entries != 1 {
				found.addf("entry on %s: the function was entered %d times, want 1, which shows the spy sees an entry", update.what, entries)
			}
		case delta == (tableCounters{}):
			found.addf("counters on %s: every counter unchanged, want the trigger to run and move one", update.what)
		}
	}
	return found
}

// TestTheTriggerReadsAndWritesOneRowAnEvent (R4, ca-trigger): the insert trigger reads at most one
// row of issue_sessions and writes at most one, through its key, for an event; a change that touches
// no pair runs no part of the update trigger.
//
//   - A first event of a pair, a session event with no issue_key, a later event and an older one,
//     in one transaction with the three row triggers immediate, read through the counters of
//     pg_stat_xact_user_tables. Controls: a function that reads the table with no key fails the first
//     event; a read-then-update function fails the older event with two fetches; a function that
//     writes a row for a later event fails that event.
//   - An event of a pair whose earlier event the fill has not read yet, then the fill, then a later
//     event. Controls: a trigger that writes two rows for the event fails it, and so does one that
//     reads the table with no key; a fill whose upsert does nothing on a conflict leaves 11:00.
//   - The fill's guard across batches. Control: a fill whose upsert has no guard leaves 12:00 over
//     08:00.
//   - A payload-only update and a no-op update leave every counter unchanged and never enter the
//     function, which a spy in place of the function's body shows. Controls: (a) the guard moved into
//     the function with the OF list and WHEN clause dropped, and (b) with the OF list kept and the
//     WHEN clause dropped, leave the counters unchanged and enter the function; (c) a trigger with
//     neither OF nor WHEN and no early return moves the counters.
func TestTheTriggerReadsAndWritesOneRowAnEvent(t *testing.T) {
	ctx := testwait.Context(t)
	readsWithNoKey := insertFunction("", "perform 1 from public.issue_sessions where first_at < new.created_at limit 1;\n"+guardedUpsert)
	readThenUpdate := insertFunction("declare current_first timestamptz;", `
		select first_at into current_first from public.issue_sessions
		 where issue_key = new.issue_key and session_id = new.actor->>'id';
		if not found then
		  insert into public.issue_sessions (issue_key, session_id, first_at)
		  values (new.issue_key, new.actor->>'id', new.created_at);
		elsif new.created_at < current_first then
		  update public.issue_sessions set first_at = new.created_at
		   where issue_key = new.issue_key and session_id = new.actor->>'id';
		end if;`)
	writesForALaterEvent := insertFunction("", `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do update set first_at = excluded.first_at;`)
	writesTwoRows := insertFunction("", `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do nothing;
		update public.issue_sessions set first_at = least(first_at, new.created_at)
		 where issue_key = new.issue_key and session_id = new.actor->>'id';`)

	t.Run("a first, a later and an older event of a pair", func(t *testing.T) {
		db := storetest.Open(t)
		seedIssues(t, ctx, db.Pool, "TRG", 1)
		if found := insertPath(t, ctx, db, ""); len(found) > 0 {
			t.Errorf("the insert path: %s", found)
		}
		requireControlFails(t, "a function that reads issue_sessions with no key", insertPath(t, ctx, db, readsWithNoKey), "first event")
		requireControlFails(t, "a read-then-update insert trigger", insertPath(t, ctx, db, readThenUpdate), "older event")
		requireControlFails(t, "an insert trigger that writes a row for a later event", insertPath(t, ctx, db, writesForALaterEvent), "later event")
	})

	t.Run("an event before the fill has ended", func(t *testing.T) {
		statements := recordedFill(t, ctx)
		if found := beforeTheFill(t, "", realFill); len(found) > 0 {
			t.Errorf("an event before the fill: %s", found)
		}
		requireControlFails(t, "a trigger that writes two rows for the event", beforeTheFill(t, writesTwoRows, realFill), "event before the fill")
		requireControlFails(t, "a trigger that reads issue_sessions with no key", beforeTheFill(t, readsWithNoKey, realFill), "event before the fill")
		doNothing := controlledFill(controlFill{statements: statements.withUpsert(t, "do nothing")})
		requireControlFails(t, "a fill whose upsert does nothing on a conflict", beforeTheFill(t, "", doNothing), "fill: the row")
	})

	t.Run("the fill's guard holds the first time across batches", func(t *testing.T) {
		statements := recordedFill(t, ctx)
		if found := guardAcrossBatches(t, realFill); len(found) > 0 {
			t.Errorf("a fill of one row a batch: %s", found)
		}
		unguarded := controlledFill(controlFill{statements: statements.withUpsert(t, "do update set first_at = excluded.first_at")})
		requireControlFails(t, "a fill whose upsert has no guard", guardAcrossBatches(t, unguarded), "fill: the row")
	})

	t.Run("a change that touches no pair runs no part of the trigger", func(t *testing.T) {
		db := storetest.Open(t)
		seedIssues(t, ctx, db.Pool, "UPD", 1)
		mustInsertEvent(t, ctx, db.Pool, "UPD-1", 1, sessionActor("s1"), after(10))
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 1 {
			t.Fatalf("issue_sessions holds %d rows after one committed session event, want 1", n)
		}
		const (
			dropTrigger       = `drop trigger events_issue_sessions_updated on events`
			triggerNoOfNoWhen = `create constraint trigger events_issue_sessions_updated after update on events
				deferrable initially deferred for each row execute function events_issue_sessions_updated()`
			triggerOfNoWhen = `create constraint trigger events_issue_sessions_updated after update of issue_key, actor, created_at on events
				deferrable initially deferred for each row execute function events_issue_sessions_updated()`
			earlyReturn = `if (old.issue_key, old.actor, old.created_at) is not distinct from (new.issue_key, new.actor, new.created_at) then return null; end if;`
		)
		if found := updateSteps(t, ctx, db, false); len(found) > 0 {
			t.Errorf("the migrated trigger's counters: %s", found)
		}
		if found := updateSteps(t, ctx, db, true, updateFunction("")); len(found) > 0 {
			t.Errorf("the migrated trigger with a spy in place of its function's body: %s", found)
		}
		const (
			nameA = "(a) the guard moved into the function, the OF list and WHEN clause dropped"
			nameB = "(b) the guard moved into the function, the OF list kept and the WHEN clause dropped"
			nameC = "(c) a trigger with neither OF nor WHEN and no early return"
		)
		guardInFunction := updateFunction(earlyReturn)
		controlA := updateSteps(t, ctx, db, true, guardInFunction, dropTrigger, triggerNoOfNoWhen)
		requireControlFails(t, nameA, controlA, "entry on a payload-only update", "entry on a no-op update")
		requireControlSpares(t, nameA, controlA, "counters on")
		controlB := updateSteps(t, ctx, db, true, guardInFunction, dropTrigger, triggerOfNoWhen)
		requireControlFails(t, nameB, controlB, "entry on a no-op update")
		requireControlSpares(t, nameB, controlB, "counters on", "entry on a payload-only update")
		controlC := updateSteps(t, ctx, db, false, dropTrigger, triggerNoOfNoWhen)
		requireControlFails(t, nameC, controlC, "counters on a payload-only update", "counters on a no-op update")
	})
}

func readsAnswerMainsRows(t *testing.T, ctx context.Context, pool *store.Pool, keys []string) (found findings, rows int) {
	t.Helper()
	gotSessionIssues := scanSessionIssues(t, ctx, pool, headReadSessionIssuesSQL, keys)
	gotRoleEvents := scanRoleEvents(t, ctx, pool, headReadRoleEventsSQL, keys)
	gotAskTurns := scanAskTurns(t, ctx, pool, headReadAskTurnsSQL, keys)
	gotStatusMarks := scanStatusMarks(t, ctx, pool, headReadStatusMarksSQL, keys)
	var (
		wantSessionIssues []sessionIssueRow
		wantRoleEvents    []roleEventRow
		wantAskTurns      []askTurnRow
		wantStatusMarks   []statusMarkRow
	)
	runOnMainSchema(t, ctx, pool, func(tx pgx.Tx) {
		wantSessionIssues = scanSessionIssues(t, ctx, tx, readMainStatement(t, "read_session_issues.sql"), keys)
		wantRoleEvents = scanRoleEvents(t, ctx, tx, readMainStatement(t, "read_role_events.sql"), keys)
		wantAskTurns = scanAskTurns(t, ctx, tx, readMainStatement(t, "read_ask_turns.sql"), keys, askTurnEventTypes)
		wantStatusMarks = scanStatusMarks(t, ctx, tx, readMainStatement(t, "read_status_marks.sql"), keys)
	})
	if diff := diffMultiset(gotSessionIssues, wantSessionIssues, compareSessionIssueRow); diff != "" {
		found.addf("readSessionIssues: %s", diff)
	}
	if diff := diffMultiset(gotRoleEvents, wantRoleEvents, compareRoleEventRow); diff != "" {
		found.addf("readRoleEvents: %s", diff)
	}
	if diff := diffOrderedList(gotAskTurns, wantAskTurns); diff != "" {
		found.addf("readAskTurns: %s", diff)
	}
	if diff := diffOrderedList(gotStatusMarks, wantStatusMarks); diff != "" {
		found.addf("readStatusMarks: %s", diff)
	}
	return found, len(wantSessionIssues) + len(wantRoleEvents) + len(wantAskTurns) + len(wantStatusMarks)
}

func openUpdateFixture(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	keys := seedIssues(t, ctx, db.Pool, "UPD", 2)
	for i, event := range []struct {
		actor string
		at    time.Time
	}{{sessionActor("s-proj"), after(5)}, {personActor, after(9)}, {personActor, after(13)}} {
		if err := insertProjectEvent(ctx, db.Pool, "UPD", i+1, event.actor, event.at); err != nil {
			t.Fatalf("insert project event %d: %v", i+1, err)
		}
	}
	mustInsertEvent(t, ctx, db.Pool, keys[0], 1, personActor, after(6))
	mustInsertEvent(t, ctx, db.Pool, keys[0], 2, sessionActor("s-x"), after(10))
	mustInsertEvent(t, ctx, db.Pool, keys[0], 3, sessionActor("s-x"), after(12))
	mustInsertEvent(t, ctx, db.Pool, keys[1], 1, sessionActor("s-y"), after(10))
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		t.Fatalf("issue_sessions differs from main's group by before any update: %s", diff)
	}
	return db
}

func recomputeCases(t *testing.T, ctx context.Context, db *store.Store) findings {
	t.Helper()
	var found findings
	run := func(label string, body func(tx pgx.Tx) error) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", label, err)
		}
		defer tx.Rollback(context.Background())
		mustExec(t, ctx, tx, "set the update trigger immediate", `set constraints events_issue_sessions_updated immediate`)
		if err := body(tx); err != nil {
			found.addf("%s: %v", label, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			found.addf("%s: commit: %v", label, err)
			return
		}
		if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
			found.addf("%s: issue_sessions differs from main's group by: %s", label, diff)
		}
	}
	pair := func(tx pgx.Tx, label, issue, session string, want time.Time, wantPresent bool) error {
		got, present, err := pairAt(ctx, tx, issue, session)
		if err != nil {
			return err
		}
		switch {
		case wantPresent && (!present || !got.Equal(want)):
			found.addf("%s: the row of (%s, %s) is %v (present %t), want %v", label, issue, session, got, present, want)
		case !wantPresent && present:
			found.addf("%s: the row of (%s, %s) is %v, want none", label, issue, session, got)
		}
		return nil
	}
	moveIn := func(tx pgx.Tx, issue string, seq int, session string, projectSeq int) error {
		_, err := tx.Exec(ctx, `
			update events set project_key = null, issue_key = $1, seq = $2, actor = $3::jsonb
			 where project_key = 'UPD' and seq = $4`, issue, seq, sessionActor(session), projectSeq)
		return err
	}
	moveOut := func(tx pgx.Tx, issue string, seq, projectSeq int) error {
		_, err := tx.Exec(ctx, `
			update events set project_key = 'UPD', issue_key = null, seq = $1, actor = $2::jsonb
			 where issue_key = $3 and seq = $4`, projectSeq, personActor, issue, seq)
		return err
	}

	run("case (i)", func(tx pgx.Tx) error {
		last, err := readTableCounters(ctx, tx)
		if err != nil {
			return err
		}
		for _, update := range []struct{ what, where string }{
			{"a project event's created_at", `project_key = 'UPD' and seq = 1`},
			{"a person's event's created_at", `issue_key = 'UPD-1' and seq = 1`},
		} {
			if _, err := tx.Exec(ctx, `update events set created_at = created_at + interval '1 hour' where `+update.where); err != nil {
				return fmt.Errorf("update %s: %w", update.what, err)
			}
			now, err := readTableCounters(ctx, tx)
			if err != nil {
				return err
			}
			if delta := now.minus(last); delta != (tableCounters{}) {
				found.addf("case (i): the update of %s moved %s, want every counter unchanged", update.what, delta)
			}
			last = now
		}
		return nil
	})
	run("case (ii)", func(tx pgx.Tx) error {
		if err := moveIn(tx, "UPD-1", 10, "s-x", 2); err != nil {
			return err
		}
		if err := pair(tx, "case (ii)", "UPD-1", "s-x", after(9), true); err != nil {
			return err
		}
		if err := moveIn(tx, "UPD-2", 10, "s-z", 3); err != nil {
			return err
		}
		return pair(tx, "case (ii)", "UPD-2", "s-z", after(13), true)
	})
	run("case (iii)", func(tx pgx.Tx) error {
		if err := moveOut(tx, "UPD-1", 10, 20); err != nil {
			return err
		}
		if err := pair(tx, "case (iii)", "UPD-1", "s-x", after(10), true); err != nil {
			return err
		}
		if err := moveOut(tx, "UPD-2", 1, 21); err != nil {
			return err
		}
		return pair(tx, "case (iii)", "UPD-2", "s-y", time.Time{}, false)
	})
	return found
}

// TestAnUpdateOfAnEventRecomputesOnlyThePairsItNames (R2): an update of an event recomputes the
// pairs that its old and its new row name, and no other. A project event and a person's event
// that change created_at move no counter of issue_sessions and raise no error; an event that moves
// into a pair gives it main's first time; one that moves out leaves the first time of the pair's
// other events, or no row. After each case issue_sessions equals main's group by.
//
// Control: an update trigger whose function recomputes the old and the new pair whatever each
// names fails case (i) with a not null violation on issue_key, since a project event names no
// pair.
func TestAnUpdateOfAnEventRecomputesOnlyThePairsItNames(t *testing.T) {
	ctx := testwait.Context(t)
	if found := recomputeCases(t, ctx, openUpdateFixture(t, ctx)); len(found) > 0 {
		t.Errorf("the update trigger: %s", found)
	}

	db := openUpdateFixture(t, ctx)
	for _, statement := range []string{
		`create or replace function events_issue_sessions_updated() returns trigger language plpgsql as $$
		begin
		  perform public.recompute_issue_session(old.issue_key, old.actor->>'id');
		  perform public.recompute_issue_session(new.issue_key, new.actor->>'id');
		  return null;
		end;
		$$`,
		`drop trigger events_issue_sessions_updated on events`,
		`create constraint trigger events_issue_sessions_updated after update on events
		   deferrable initially deferred for each row execute function events_issue_sessions_updated()`,
	} {
		mustExec(t, ctx, db.Pool, "install the control's update trigger", statement)
	}
	found := recomputeCases(t, ctx, db)
	requireControlFails(t, "an update function that recomputes both sides whatever each names", found, "case (i)")
	if !store.TextNamesSQLState(found.String(), pgerrcode.NotNullViolation) {
		t.Errorf("the control fails case (i) with %q, want a not null violation (SQLSTATE %s)", found, pgerrcode.NotNullViolation)
	}
}

func deleteScenario(t *testing.T, ctx context.Context, db *store.Store) findings {
	t.Helper()
	var found findings
	now := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	a := legiontest.Seed(t, db.Pool, legiontest.Spec{Project: "DELA", Trees: 1, Now: now})
	b := legiontest.Seed(t, db.Pool, legiontest.Spec{Project: "DELB", Trees: 1, Now: now})
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		t.Fatalf("issue_sessions differs from main's group by after the seeds, before any delete: %s", diff)
	}
	pairsOf := func(project string) int {
		return countOf(t, ctx, db.Pool, `select count(*) from issue_sessions where issue_key like $1`, project+"-%")
	}
	pairsB := pairsOf("DELB")
	if pairsOf("DELA") == 0 || pairsB == 0 {
		t.Fatalf("the seeds wrote %d and %d pairs, want pairs in both projects", pairsOf("DELA"), pairsB)
	}

	var issue, session string
	if err := db.Pool.QueryRow(ctx, `
		select issue_key, actor->>'id' from events
		 where issue_key like 'DELA-%' and actor->>'kind' = 'session' and actor->>'id' is not null
		 group by 1, 2 having count(distinct created_at) >= 2
		 order by 1, 2 limit 1`).Scan(&issue, &session); err != nil {
		t.Fatalf("find a pair of DELA with events at two different times: %v", err)
	}
	oldest, _, err := pairAt(ctx, db.Pool, issue, session)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db.Pool, "delete the pair's oldest event", `
		delete from events where id = (
			select id from events
			 where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2
			 order by created_at, id limit 1)`, issue, session)
	var second time.Time
	if err := db.Pool.QueryRow(ctx, `
		select min(created_at) from events
		 where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2`, issue, session).Scan(&second); err != nil {
		t.Fatalf("read the pair's second oldest event: %v", err)
	}
	second = second.UTC()
	if !second.After(oldest) {
		t.Fatalf("the pair (%s, %s) holds a second event at %v, not after its first at %v, so the delete moves nothing", issue, session, second, oldest)
	}
	if got, present, err := pairAt(ctx, db.Pool, issue, session); err != nil {
		t.Fatal(err)
	} else if !present || !got.Equal(second) {
		found.addf("oldest event deleted: the row of (%s, %s) is %v (present %t), want %v, the second oldest event's time", issue, session, got, present, second)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("oldest event deleted: issue_sessions differs from main's group by: %s", diff)
	}

	seq := countOf(t, ctx, db.Pool, `select coalesce(max(seq), 0) + 1 from events where issue_key = $1`, issue)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := insertEvent(ctx, tx, issue, seq, sessionActor("s-insert-delete"), after(30)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from events where issue_key = $1 and seq = $2`, issue, seq)
		return err
	}); err != nil {
		t.Fatalf("insert and delete one event in one transaction: %v", err)
	}
	if got, present, err := pairAt(ctx, db.Pool, issue, "s-insert-delete"); err != nil {
		t.Fatal(err)
	} else if present {
		found.addf("insert then delete: the new pair's row is %v, want none", got)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("insert then delete: issue_sessions differs from main's group by: %s", diff)
	}

	mustExec(t, ctx, db.Pool, "delete the events of project DELA", `delete from events e using issues i where e.issue_key = i.key and i.project_key = $1`, "DELA")
	if n := pairsOf("DELA"); n != 0 {
		found.addf("project delete: %d pairs of the deleted project remain, want 0", n)
	}
	if n := pairsOf("DELB"); n != pairsB {
		found.addf("project delete: the other project holds %d pairs, want its %d unchanged", n, pairsB)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("project delete: issue_sessions differs from main's group by: %s", diff)
	}
	reads, rows := readsAnswerMainsRows(t, ctx, db.Pool, slices.Concat(a.Keys, b.Keys))
	if rows == 0 {
		t.Fatal("the four reads answered no row over the other project, so their comparison with main's proves nothing")
	}
	for _, read := range reads {
		found.addf("project delete: %s", read)
	}
	return found
}

// TestDeletingEventsKeepsIssueSessionsEqualToEvents (R2): a delete of events leaves issue_sessions
// equal to main's group by over the events left, in three deletes: the oldest event of a pair of
// several (the row's first_at moves to the second oldest), an INSERT then a DELETE in one
// transaction (no row), and a delete of a project's events through issues, which does not name
// issue_sessions (no pair of the deleted project, the other project's unchanged). All four reads
// answer main's rows after it.
//
// Control: with events_issue_sessions_deleted dropped the deleted project's pairs stay, and the
// checks fail.
func TestDeletingEventsKeepsIssueSessionsEqualToEvents(t *testing.T) {
	ctx := testwait.Context(t)
	if found := deleteScenario(t, ctx, storetest.Open(t)); len(found) > 0 {
		t.Errorf("deleting events: %s", found)
	}

	db := storetest.Open(t)
	mustExec(t, ctx, db.Pool, "drop the delete trigger", `drop trigger events_issue_sessions_deleted on events`)
	requireControlFails(t, "events_issue_sessions_deleted dropped", deleteScenario(t, ctx, db),
		"oldest event deleted", "insert then delete", "project delete: ")
}

func truncateScenario(t *testing.T, ctx context.Context, db *store.Store) findings {
	t.Helper()
	var found findings
	now := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	a := legiontest.Seed(t, db.Pool, legiontest.Spec{Project: "TRA", Trees: 1, Now: now})
	if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n == 0 {
		t.Fatal("the seed wrote no pair, so the truncate has none to remove")
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		t.Fatalf("issue_sessions differs from main's group by after the seed, before the truncate: %s", diff)
	}
	mustExec(t, ctx, db.Pool, "reset the event log", `truncate events restart identity cascade`)
	if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 0 {
		found.addf("truncate: issue_sessions holds %d pairs after the truncate of events, want none", n)
	}
	b := legiontest.Seed(t, db.Pool, legiontest.Spec{Project: "TRB", Trees: 1, Now: now})
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("new log: issue_sessions differs from main's group by: %s", diff)
	}
	reads, rows := readsAnswerMainsRows(t, ctx, db.Pool, slices.Concat(a.Keys, b.Keys))
	if rows == 0 {
		t.Fatal("the four reads answered no row over the new log, so their comparison with main's proves nothing")
	}
	for _, read := range reads {
		found.addf("new log: %s", read)
	}
	return found
}

// TestATruncateOfEventsEmptiesIssueSessions (R2): `truncate events restart identity cascade` runs
// no delete trigger and, issue_sessions having no foreign key, cascades to nothing, so
// events_issue_sessions_truncated leaves no pair. After a new log the table equals main's group by
// and both pair reads (every read, here) answer main's rows.
//
// Control: with events_issue_sessions_truncated dropped the old pairs stay, and the checks fail.
func TestATruncateOfEventsEmptiesIssueSessions(t *testing.T) {
	ctx := testwait.Context(t)
	if found := truncateScenario(t, ctx, storetest.Open(t)); len(found) > 0 {
		t.Errorf("truncating events: %s", found)
	}

	db := storetest.Open(t)
	mustExec(t, ctx, db.Pool, "drop the truncate trigger", `drop trigger events_issue_sessions_truncated on events`)
	requireControlFails(t, "events_issue_sessions_truncated dropped", truncateScenario(t, ctx, db), "truncate: ", "new log: ")
}

func checkFillRead(tb testing.TB, name string, plan json.RawMessage, rows int, keyset bool) {
	tb.Helper()
	if explaintest.SeqScansRelation(tb, plan, "events") {
		tb.Errorf("%s reads events with a sequential scan", name)
	}
	var through bool
	var cond string
	for _, node := range explaintest.Nodes(tb, plan) {
		if node.Relation == "events" && node.Index == "events_issue_key_seq_key" {
			through, cond = true, node.IndexCond
		}
	}
	if !through {
		tb.Errorf("%s does not read events through events_issue_key_seq_key", name)
	}
	if keyset && !(strings.Contains(cond, "issue_key") && strings.Contains(cond, "seq")) {
		tb.Errorf("%s reads events_issue_key_seq_key with the index condition %q, want one on (issue_key, seq)", name, cond)
	}
	if _, read := rowsReadByTable(tb, plan); read["events"] > int64(rows) {
		tb.Errorf("%s reads %d rows of events, want at most the batch's %d", name, read["events"], rows)
	}
}

func sqlLiteral(t *testing.T, arg any) string {
	t.Helper()
	switch value := arg.(type) {
	case string:
		return store.QuoteLiteral(value)
	case int, int32, int64:
		return fmt.Sprint(value)
	}
	t.Fatalf("a fill statement's argument is a %T, want a string or an integer", arg)
	return ""
}

var firstBatchOrder = regexp.MustCompile(`order by issue_key, seq\s+limit \$1`)

// TestTheFillReadsEventsByItsKey (R5): under a generic plan, the first batch statement and the
// keyset statement of every later batch, as FillIssueSessions sent them, each read events through
// events_issue_key_seq_key with no sequential scan, the keyset statement with an Index Cond on
// (issue_key, seq), and each reads at most IssueSessionsFillRows rows of events.
//
// Control (beyond the plan's list, to show the check can fail): the first batch statement ordered
// by created_at and id instead of by its key reads events through another path and fails it.
func TestTheFillReadsEventsByItsKey(t *testing.T) {
	ctx := testwait.Context(t)
	const issues, perIssue, rows = 40, 40, 200
	db := storetest.Open(t)
	mustExec(t, ctx, db.Pool, "seed the project", `insert into projects (key, name, default_assignee) values ('RD', 'RD', 'alice')`)
	mustExec(t, ctx, db.Pool, "seed the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RD-' || g, 'RD', g, 'Issue ' || g, '{"kind":"user","id":"alice"}', lpad(g::text, 4, '0')
		  from generate_series(1, $1::int) as g`, issues)
	mustExec(t, ctx, db.Pool, "seed the events", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'RD-' || i, s, 'comment.created',
		       jsonb_build_object('kind', 'session', 'id', 's-' || i || '-' || (s % 5)),
		       '{}'::jsonb, false, $1::timestamptz + (i * 100 + s) * interval '1 second'
		  from generate_series(1, $2::int) as i, generate_series(1, $3::int) as s`, after(1), issues, perIssue)
	oweTheFill(t, ctx, db.Pool, true)
	mustExec(t, ctx, db.Pool, "analyze events", `analyze events`)
	db.IssueSessionsFillRows = rows
	recorded := recordFill(t, ctx, db)

	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer conn.Release()
	firstPlan := explaintest.AnalyzedGenericPlan(t, ctx, conn, "fill_first_batch", recorded.first.sql,
		[]string{"bigint"}, []string{sqlLiteral(t, recorded.first.args[0])})
	nextPlan := explaintest.AnalyzedGenericPlan(t, ctx, conn, "fill_next_batch", recorded.next.sql,
		[]string{"text", "integer", "bigint"},
		[]string{sqlLiteral(t, recorded.next.args[0]), sqlLiteral(t, recorded.next.args[1]), sqlLiteral(t, recorded.next.args[2])})
	checkFillRead(t, "the first batch statement", firstPlan, rows, false)
	checkFillRead(t, "the keyset statement", nextPlan, rows, true)

	if n := len(firstBatchOrder.FindAllString(recorded.first.sql, -1)); n != 1 {
		t.Fatalf("the first batch statement orders its batch by (issue_key, seq) %d times, want once, so the control cannot rewrite it:\n%s", n, recorded.first.sql)
	}
	byCreatedAt := firstBatchOrder.ReplaceAllLiteralString(recorded.first.sql, "order by created_at, id limit $1")
	controlPlan := explaintest.AnalyzedGenericPlan(t, ctx, conn, "fill_first_batch_by_created_at", byCreatedAt,
		[]string{"bigint"}, []string{sqlLiteral(t, recorded.first.args[0])})
	explaintest.RequireControlFails(t, "the first batch statement ordered by created_at", "the control",
		"a read of events through events_issue_key_seq_key from a read through another path", controlPlan,
		func(tb testing.TB) { checkFillRead(tb, "the control", controlPlan, rows, false) })
}

func openOwedFill(t *testing.T, ctx context.Context, count int) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	keys := seedIssues(t, ctx, db.Pool, "FIL", count)
	for i, key := range keys {
		for seq := 1; seq <= 2; seq++ {
			mustInsertEvent(t, ctx, db.Pool, key, seq, sessionActor(fmt.Sprintf("s-%d-%d", i+1, seq)), after(float64(1+2*i+seq)))
		}
	}
	oweTheFill(t, ctx, db.Pool, true)
	db.IssueSessionsFillRows = 2
	return db
}

func fillXmins(t *testing.T, fill func(ctx context.Context, db *store.Store) error) (int, findings) {
	t.Helper()
	ctx := testwait.Context(t)
	var found findings
	db := openOwedFill(t, ctx, 5)
	if err := fill(ctx, db); err != nil {
		t.Fatalf("fill: %v", err)
	}
	xmins := countOf(t, ctx, db.Pool, `select count(distinct xmin::text) from issue_sessions`)
	if xmins < 4 {
		found.addf("xmin: the rows hold the xmin of %d transactions, want at least 4", xmins)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("answer: issue_sessions differs from main's group by: %s", diff)
	}
	return xmins, found
}

func writerBesideAStalledBatch(t *testing.T, fill func(ctx context.Context, db *store.Store) error) findings {
	t.Helper()
	ctx := testwait.Context(t)
	var found findings
	db := openOwedFill(t, ctx, 5)

	holder := holdProgressRow(t, ctx, db)
	defer holder.Rollback(context.Background())
	done := make(chan error, 1)
	go func() { done <- fill(ctx, db) }()
	storetest.WaitForLockWaiters(t, holder, 1)

	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer writer.Rollback(context.Background())
	mustExec(t, ctx, writer, "bound the writer's inserts", `set local lock_timeout = '1s'`)
	var writerPID int32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatalf("read the writer's backend pid: %v", err)
	}
	inserted := true
	for _, event := range []struct{ issue, session string }{{"FIL-1", "w1"}, {"FIL-5", "w2"}} {
		insertDone := make(chan error, 1)
		go func() {
			insertDone <- insertEvent(ctx, writer, event.issue, 3, sessionActor(event.session), after(20))
		}()
		var insertErr error
		queued := testwait.Until(t, "the writer's insert to return or queue on events", func() (bool, bool) {
			select {
			case insertErr = <-insertDone:
				return false, true
			default:
			}
			var waiting bool
			if err := db.Pool.QueryRow(ctx, `
				select exists (
					select from pg_locks l
					 where l.database = (select oid from pg_database where datname = current_database())
					   and l.relation = 'public.events'::regclass
					   and l.pid = $1 and not l.granted)`, writerPID).Scan(&waiting); err != nil {
				t.Fatalf("read the writer's lock on events: %v", err)
			}
			return waiting, waiting
		})
		if queued {
			found.addf("insert: the insert of an event of %s queued on events while batch 1 was open", event.issue)
			mustExec(t, ctx, db.Pool, "cancel the writer queued on events", `select pg_cancel_backend($1)`, writerPID)
			_ = testwait.Receive(t, "the cancelled writer's insert to return", insertDone)
			inserted = false
			break
		}
		if insertErr != nil {
			found.addf("insert: the insert of an event of %s did not return while batch 1 was open: %v", event.issue, insertErr)
			inserted = false
			break
		}
	}
	if inserted {
		mustExec(t, ctx, writer, "stop bounding the writer", `set local lock_timeout = 0`)
		triggerDone := make(chan error, 1)
		go func() {
			_, err := writer.Exec(ctx, `set constraints events_issue_sessions_inserted immediate`)
			triggerDone <- err
		}()
		storetest.WaitForLockWaiters(t, holder, 2)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let batch 1 go: %v", err)
		}
		if err := testwait.Receive(t, "the writer's trigger to take its lock", triggerDone); err != nil {
			t.Fatalf("the writer's set constraints: %v", err)
		}
		cursor := "no progress row"
		var issue *string
		var seq *int32
		if err := writer.QueryRow(ctx, `select issue_key, seq from issue_sessions_fill`).Scan(&issue, &seq); err == nil {
			cursor = "null, null"
			if issue != nil && seq != nil {
				cursor = fmt.Sprintf("%s, %d", *issue, *seq)
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("the writer's read of the cursor: %v", err)
		}
		if cursor != "FIL-1, 2" {
			found.addf("cursor: the writer read %q once its trigger had waited, want batch 1's end FIL-1, 2", cursor)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatalf("commit the writer: %v", err)
		}
	} else {
		_ = writer.Rollback(ctx)
		_ = holder.Rollback(ctx)
	}
	if err := testwait.Receive(t, "the fill to end", done); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("answer: issue_sessions differs from main's group by: %s", diff)
	}
	return found
}

func holdProgressRow(t *testing.T, ctx context.Context, db *store.Store) pgx.Tx {
	t.Helper()
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the helper's transaction: %v", err)
	}
	var cursorIssue *string
	var cursorSeq *int32
	if err := holder.QueryRow(ctx, `select issue_key, seq from issue_sessions_fill for update`).Scan(&cursorIssue, &cursorSeq); err != nil {
		_ = holder.Rollback(context.Background())
		t.Fatalf("hold the progress row: %v", err)
	}
	return holder
}

// TestTheFillCommitsBatchByBatch (R5, ca-fill): the fill commits each batch in a transaction of its
// own, and takes no lock on events that blocks a write.
//
//   - At IssueSessionsFillRows = 2 over pre-trigger events of more than three batches, the table's
//     rows hold the xmin of at least four transactions. Control (i): a fill in one transaction
//     leaves one xmin.
//   - A writer waits for at most one batch: with batch 1 stalled after its work and before its
//     commit, a writer's inserts of events return before the batch is let go, its trigger then waits
//     for batch 1, and it reads batch 1's end from the cursor. Controls: (i) a fill in one
//     transaction makes the writer wait for the whole fill, so its cursor read shows the fill done;
//     (ii) a fill that runs `lock table events in share mode` before its cursor update makes the
//     insert wait on events; the test reads that wait from pg_locks, cancels it and records it as
//     queued on events.
func TestTheFillCommitsBatchByBatch(t *testing.T) {
	ctx := testwait.Context(t)
	statements := recordedFill(t, ctx)
	oneTransaction := controlledFill(controlFill{statements: statements, oneTransaction: true})
	shareLocked := controlledFill(controlFill{statements: statements, shareLockBeforeCursor: true})

	t.Run("the rows hold the xmin of at least four transactions", func(t *testing.T) {
		if xmins, found := fillXmins(t, realFill); len(found) > 0 {
			t.Errorf("a fill of two rows a batch: %s (%d distinct xmin)", found, xmins)
		}
		xmins, found := fillXmins(t, oneTransaction)
		requireControlFails(t, "(i) a fill in one transaction", found, "xmin")
		if xmins != 1 {
			t.Errorf("a fill in one transaction leaves %d distinct xmin, want 1", xmins)
		}
	})

	t.Run("a writer waits for at most one batch", func(t *testing.T) {
		if found := writerBesideAStalledBatch(t, realFill); len(found) > 0 {
			t.Errorf("a writer beside a stalled batch: %s", found)
		}
		requireControlFails(t, "(i) a fill in one transaction", writerBesideAStalledBatch(t, oneTransaction), "cursor")
		requireControlFails(t, "(ii) a fill that locks events in share mode before its cursor update", writerBesideAStalledBatch(t, shareLocked), "insert")
	})
}

type lockAttempts struct{ count atomic.Int64 }

func (l *lockAttempts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if normalizedSQL(data.SQL) == lockTableAttempt {
		l.count.Add(1)
	}
	return ctx
}

func (l *lockAttempts) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type fillReturn struct {
	err      error
	progress int
	early    bool
}

func twoFillsAtOnce(t *testing.T, fill func(ctx context.Context, db *store.Store) error) findings {
	t.Helper()
	ctx := testwait.Context(t)
	var found findings
	db := openOwedFill(t, ctx, 5)
	var attempts [2]lockAttempts
	var fills [2]*store.Store
	for i, process := range []*store.Store{db, storetest.SecondProcess(t, db)} {
		fills[i] = storetest.TracedStore(t, process, &attempts[i])
		fills[i].IssueSessionsFillRows = 2
	}

	holder := holdProgressRow(t, ctx, db)
	defer holder.Rollback(context.Background())

	var released atomic.Bool
	var returned atomic.Int64
	results := make(chan fillReturn, len(fills))
	for _, process := range fills {
		go func() {
			err := fill(ctx, process)
			early := !released.Load()
			var progress int
			if readErr := process.Pool.QueryRow(ctx, `select count(*) from issue_sessions_fill`).Scan(&progress); readErr != nil && err == nil {
				err = readErr
			}
			returned.Add(1)
			results <- fillReturn{err: err, progress: progress, early: early}
		}()
	}

	storetest.WaitForLockWaiters(t, holder, 1)
	testwait.Until(t, "a call to return or the second fill to try the table lock four times", func() (string, bool) {
		tried := attempts[0].count.Load() + attempts[1].count.Load()
		return fmt.Sprintf("%d lock attempts, %d returns", tried, returned.Load()), returned.Load() > 0 || tried >= 5
	})
	released.Store(true)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the progress row go: %v", err)
	}
	for range fills {
		result := testwait.Receive(t, "a call of the fill to return", results)
		switch {
		case result.err != nil:
			found.addf("fill: a call failed: %v", result.err)
		case result.early:
			found.addf("return: a call returned while the progress row was still held, with %d progress rows left", result.progress)
		case result.progress != 0:
			found.addf("return: a call returned with %d progress rows left, want none", result.progress)
		}
	}
	if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions_fill`); n != 0 {
		found.addf("return: %d progress rows are left after both calls returned, want none", n)
	}
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("answer: issue_sessions differs from main's group by: %s", diff)
	}
	return found
}

// TestTwoFillsEachReturnOnlyOnceTheFillHasEnded (R5, ca-fill): two store.FillIssueSessions calls
// started at once on two stores of one database each return only once the progress row is gone.
// With the progress row held after the work of one batch, neither has returned, and at each
// call's return its own read finds no progress row; afterwards issue_sessions equals main's group
// by.
//
// Control: a fill that treats 55P03 as "another process fills" and returns returns while the
// progress row is still there, and the checks fail it.
func TestTwoFillsEachReturnOnlyOnceTheFillHasEnded(t *testing.T) {
	ctx := testwait.Context(t)
	statements := recordedFill(t, ctx)
	if found := twoFillsAtOnce(t, realFill); len(found) > 0 {
		t.Errorf("two fills at once: %s", found)
	}
	gives := controlledFill(controlFill{statements: statements, returnWhenLocked: true})
	requireControlFails(t, "a fill that returns on "+pgerrcode.LockNotAvailable, twoFillsAtOnce(t, gives), "return: ")
}

const (
	issueSessionsFillRowMigration = 20261204124952
	fillRowCondition              = "where exists (select from public.events)"
)

func applyFillRow(t *testing.T, ctx context.Context, db *store.Store, condition func(emptyAtTriggers bool) string, emptyAtTriggers bool) {
	t.Helper()
	if condition == nil {
		if err := db.MigrateThrough(ctx, issueSessionsFillRowMigration); err != nil {
			t.Fatalf("migrate through the fill row: %v", err)
		}
		return
	}
	text, err := store.MigrationText(issueSessionsFillRowMigration)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(text, fillRowCondition); n != 1 {
		t.Fatalf("the fill-row migration holds %q %d times, want once, so the control cannot rewrite it", fillRowCondition, n)
	}
	mustExec(t, ctx, db.Pool, "apply the fill-row migration with another condition", strings.Replace(text, fillRowCondition, condition(emptyAtTriggers), 1))
}

func progressRow(t *testing.T, ctx context.Context, q sqlRunner) (rows int, notStarted bool) {
	t.Helper()
	if err := q.QueryRow(ctx, `select count(*), coalesce(bool_and(issue_key is null and seq is null), true) from issue_sessions_fill`).Scan(&rows, &notStarted); err != nil {
		t.Fatalf("read the progress row: %v", err)
	}
	return rows, notStarted
}

var emptyLogCases = []struct {
	name string
	run  func(t *testing.T, ctx context.Context, condition func(bool) string) findings
}{
	{"case (i)", func(t *testing.T, ctx context.Context, condition func(bool) string) findings {
		var found findings
		db := openBeforeIssueSessions(t)
		keys := seedIssues(t, ctx, db.Pool, "EMP", 1)
		if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
			t.Fatalf("migrate through the triggers: %v", err)
		}
		applyFillRow(t, ctx, db, condition, true)
		if rows, _ := progressRow(t, ctx, db.Pool); rows != 0 {
			found.addf("case (i): issue_sessions_fill holds %d rows on an empty log, want none", rows)
		}
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(9))
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 1 {
			found.addf("case (i): the first session event left %d pairs, want 1", n)
		}
		if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
			found.addf("case (i): issue_sessions differs from main's group by: %s", diff)
		}
		return found
	}},
	{"case (ii)", func(t *testing.T, ctx context.Context, condition func(bool) string) findings {
		var found findings
		db := openBeforeIssueSessions(t)
		keys := seedIssues(t, ctx, db.Pool, "EMP", 1)
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(9))
		if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
			t.Fatalf("migrate through the triggers: %v", err)
		}
		applyFillRow(t, ctx, db, condition, false)
		if rows, notStarted := progressRow(t, ctx, db.Pool); rows != 1 || !notStarted {
			found.addf("case (ii): issue_sessions_fill holds %d rows (every cursor column null: %t), want one with both cursor columns null", rows, notStarted)
		}
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 0 {
			found.addf("case (ii): issue_sessions holds %d pairs before the fill, want none", n)
		}
		if err := realFill(ctx, db); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if rows, _ := progressRow(t, ctx, db.Pool); rows != 0 {
			found.addf("case (ii): issue_sessions_fill holds %d rows after the fill, want none", rows)
		}
		if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
			found.addf("case (ii): issue_sessions differs from main's group by after the fill: %s", diff)
		}
		return found
	}},
	{"case (iii)", func(t *testing.T, ctx context.Context, condition func(bool) string) findings {
		var found findings
		db := openBeforeIssueSessions(t)
		keys := seedIssues(t, ctx, db.Pool, "EMP", 1)
		if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
			t.Fatalf("migrate through the triggers: %v", err)
		}
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(9))
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 1 {
			found.addf("case (iii): the trigger left %d pairs for the committed event, want 1", n)
		}
		applyFillRow(t, ctx, db, condition, true)
		if rows, notStarted := progressRow(t, ctx, db.Pool); rows != 1 || !notStarted {
			found.addf("case (iii): issue_sessions_fill holds %d rows (every cursor column null: %t), want one with both cursor columns null", rows, notStarted)
		}
		if err := realFill(ctx, db); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if rows, _ := progressRow(t, ctx, db.Pool); rows != 0 {
			found.addf("case (iii): issue_sessions_fill holds %d rows after the fill, want none", rows)
		}
		if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
			found.addf("case (iii): issue_sessions differs from main's group by after the fill: %s", diff)
		}
		return found
	}},
}

// TestAnEmptyLogOwesNoFill (R5, ca-fill): a database whose events holds no row when the fill-row
// migration runs owes no fill, and one with an event owes one, in three cases.
//
//	(i)   migrated through the fill row with no event: issue_sessions_fill holds no row, a first
//	      session event writes its pair through the trigger, and issue_sessions equals main's group by;
//	(ii)  given one session event before this change's migrations, then migrated through the fill row:
//	      issue_sessions_fill holds one row with both cursor columns null, issue_sessions holds no
//	      pair, and after store.FillIssueSessions the row is gone and issue_sessions equals main's
//	      group by;
//	(iii) migrated through the trigger migration on an empty log, given one committed session event
//	      (the trigger wrote its pair), then migrated through the fill row: that migration still
//	      writes the row, which shows it checks the log when it runs and not when the triggers are
//	      made, and the fill leaves main's group by.
//
// Controls, each a run of the migration's own text with its condition replaced (and each required
// to fail exactly the cases its defect must): a migration that writes its row unconditionally
// fails (i); one that writes no row fails (ii) and (iii); one that holds a check recorded when the
// triggers were installed on an empty log fails (iii).
//
// The real cases, full-head check and each control run beside one another on independent clones.
// Each parallel subtest owns its testing.T, so a failed migration ends only its own scenario.
func TestAnEmptyLogOwesNoFill(t *testing.T) {
	t.Run("the fill-row migration", func(t *testing.T) {
		t.Parallel()
		for _, c := range emptyLogCases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				if found := c.run(t, ctx, nil); len(found) > 0 {
					t.Errorf("%s with the fill-row migration: %s", c.name, found)
				}
			})
		}
	})
	t.Run("the tree's own head", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		head := storetest.Open(t)
		if rows, _ := progressRow(t, ctx, head.Pool); rows != 0 {
			t.Errorf("the tree's own head holds %d rows in issue_sessions_fill, want none", rows)
		}
		mustInsertEvent(t, ctx, head.Pool, seedIssues(t, ctx, head.Pool, "EMP", 1)[0], 1, sessionActor("s1"), after(9))
		if n := countOf(t, ctx, head.Pool, `select count(*) from issue_sessions`); n != 1 {
			t.Errorf("the first session event on the tree's own head left %d pairs, want 1", n)
		}
		if diff := pairsDiff(t, ctx, head.Pool); diff != "" {
			t.Errorf("on the tree's own head issue_sessions differs from main's group by: %s", diff)
		}
	})
	for _, control := range []struct {
		name      string
		condition func(emptyAtTriggers bool) string
		fails     []string
	}{
		{"a fill-row migration that writes its row unconditionally", func(bool) string { return "where true" }, []string{"case (i)"}},
		{"a fill-row migration that writes no row", func(bool) string { return "where false" }, []string{"case (ii)", "case (iii)"}},
		{
			"a fill-row migration that holds a check recorded when the triggers were installed on an empty log",
			func(emptyAtTriggers bool) string { return fmt.Sprintf("where %t", !emptyAtTriggers) },
			[]string{"case (iii)"},
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			var all findings
			byCase := make([]findings, len(emptyLogCases))
			t.Run("cases", func(t *testing.T) {
				for i, c := range emptyLogCases {
					t.Run(c.name, func(t *testing.T) {
						t.Parallel()
						ctx := testwait.Context(t)
						found := c.run(t, ctx, control.condition)
						if failed, want := len(found) > 0, slices.Contains(control.fails, c.name); failed != want {
							t.Errorf("control %q: %s fails the checks: %t, want %t (%s)", control.name, c.name, failed, want, found)
						}
						byCase[i] = found
					})
				}
			})
			for _, found := range byCase {
				all = append(all, found...)
			}
			requireControlFails(t, control.name, all, control.fails...)
		})
	}
}
