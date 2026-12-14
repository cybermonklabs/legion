package metrics

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of this file are the checks of the write side of issue_sessions (ca-trigger and
// ca-fill): the four triggers of 20261204124951_events_issue_sessions,
// which keep the table equal to what main's group by reads from events, and the fill-row migration
// 20261204124952, which writes the fill's progress row where the log holds an event as it runs. A
// control is a deliberate defect: a function, a trigger or a migration that differs from the real
// one in the one respect its test names, run on a database or in a transaction of its own, and the
// test requires the checks to fail it. Production code carries no seam for a control, so each
// control replaces a function or a trigger in SQL, or rewrites one clause of a migration's text
// (store.MigrationText).

// issueSessionsTriggersMigration is the version of 20261204124951_events_issue_sessions.up.sql,
// the migration that creates the triggers: a database migrated through it has the table and its
// triggers and is as the release that holds only those leaves it.
const issueSessionsTriggersMigration = 20261204124951

const (
	// mainIssueSessionsSQL is main's answer for the table: the first time of each (issue, session)
	// pair, as legion/phase_work.go's sessionWrote reads it from events.
	mainIssueSessionsSQL = `select issue_key, actor->>'id', min(created_at) from events where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null group by 1, 2`
	// issueSessionsSQL is the table's own rows.
	issueSessionsSQL = `select issue_key, session_id, first_at from issue_sessions`
	// rowTriggersImmediate makes the three row triggers fire at the statement that queues them.
	rowTriggersImmediate = `set constraints events_issue_sessions_inserted, events_issue_sessions_updated, events_issue_sessions_deleted immediate`
)

// sqlRunner is what a pool and a transaction share that these tests write and read through.
type sqlRunner interface {
	rowsQueryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// findings are what a scenario found wrong with the code it ran, each a line that starts with the
// name of the check that failed. A scenario never fails the test: the real code's test requires
// none, and each control's test requires the findings its defect must cause.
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

// requireControlFails fails t unless found, what the checks said of the control name, holds a
// finding that starts with each of want.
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

// requireControlSpares fails t where found, what the checks said of the control name, holds a
// finding that starts with one of spared: a control that must fail one check and no other.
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

// seedIssues writes project and its issues project-1 to project-count, and answers their keys.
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

// insertEvent is a bare insert of one event of an issue, which is how a test writes the events a
// database held before the triggers, and how it writes one the triggers must see.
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

// insertProjectEvent is a bare insert of one event of a project, whose issue_key is null
// (store/migrations/0021_project_events.up.sql).
func insertProjectEvent(ctx context.Context, q sqlRunner, project string, seq int, actor string, at time.Time) error {
	_, err := q.Exec(ctx, `
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)`, project, seq, actor, at)
	return err
}

// pairsDiff compares the table's rows with main's group by over events, as multisets, and says
// what differs, or answers "".
func pairsDiff(t *testing.T, ctx context.Context, q sqlRunner) string {
	t.Helper()
	return diffMultiset(scanRoleEvents(t, ctx, q, issueSessionsSQL), scanRoleEvents(t, ctx, q, mainIssueSessionsSQL), compareRoleEventRow)
}

// pairAt is the first_at the table holds for a pair, and whether it holds a row for it.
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

// tableCounters are the counters of issue_sessions in pg_stat_xact_user_tables: what the
// transaction has scanned, fetched and written of it so far.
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

// What the controls build the functions they put in place of the triggers' own from.
const (
	// guardedUpsert is the insert trigger's one statement.
	guardedUpsert = `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < public.issue_sessions.first_at;`
	// updateSpy counts, in a setting local to the transaction, each entry into the update
	// trigger's function.
	updateSpy = `perform set_config('test.upd_entered', (coalesce(nullif(current_setting('test.upd_entered', true), ''), '0')::int + 1)::text, true);`
)

// insertFunction is a create or replace of the insert trigger's function with the declarations
// and body given.
func insertFunction(declare, body string) string {
	return "create or replace function events_issue_sessions_inserted() returns trigger language plpgsql as $$\n" +
		declare + "\nbegin\n" + body + "\nreturn null;\nend;\n$$"
}

// updateFunction is a create or replace of the update trigger's function with body after the
// entry spy.
func updateFunction(body string) string {
	return "create or replace function events_issue_sessions_updated() returns trigger language plpgsql as $$\nbegin\n" +
		updateSpy + "\n" + body + "\nreturn null;\nend;\n$$"
}

// insertPath runs the insert trigger's own steps for the events of one pair: a first event, a
// session event with no issue_key, a later event and an older one. It runs them in a transaction it
// rolls back, with the three row triggers immediate, and reads the counters of issue_sessions after
// each.
//
// A first event inserts one row and fetches none; a later one fetches the pair's row and writes
// none; an older one fetches it and updates it; a session event with no issue_key runs no part of
// the trigger. Every one of them reaches the table through its key.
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

// updateSteps is the part of the trigger test for a change that touches no pair. A session event of
// a pair is updated three ways in a transaction that is rolled back, with the update trigger
// immediate: its payload alone, its actor set to itself, and its created_at moved by a second. The
// table's counters are read after each. Where spied is set, ddl has put a spy in place of the
// update trigger's function body, which counts each entry into the function in a setting local to
// the transaction, and the entries after each update are read too; the migrated trigger's OF list
// and WHEN clause stay as they are unless ddl replaces the trigger.
//
// Without the spy (the real function runs) a payload-only and a no-op update must move no counter,
// and the update of created_at must move one, so that a counter shows a run of the trigger. With it
// the function must be entered by neither of the first two and once by the third.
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
//     event, and so does a trigger that writes two rows for it; a read-then-update function fails
//     the older event with two fetches; a function that writes a row for a later event fails that
//     event.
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
		requireControlFails(t, "a trigger that writes two rows for the event", insertPath(t, ctx, db, writesTwoRows), "first event")
		requireControlFails(t, "a read-then-update insert trigger", insertPath(t, ctx, db, readThenUpdate), "older event")
		requireControlFails(t, "an insert trigger that writes a row for a later event", insertPath(t, ctx, db, writesForALaterEvent), "later event")
	})

	t.Run("a change that touches no pair runs no part of the trigger", func(t *testing.T) {
		db := storetest.Open(t)
		seedIssues(t, ctx, db.Pool, "UPD", 1)
		mustInsertEvent(t, ctx, db.Pool, "UPD-1", 1, sessionActor("s1"), after(10))
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 1 {
			t.Fatalf("issue_sessions holds %d rows after one committed session event, want 1", n)
		}
		const (
			dropTrigger = `drop trigger events_issue_sessions_updated on events`
			// The controls' triggers are constraint triggers like the migrated one, so that the
			// set constraints of the steps names each of them.
			triggerNoOfNoWhen = `create constraint trigger events_issue_sessions_updated after update on events
				deferrable initially deferred for each row execute function events_issue_sessions_updated()`
			triggerOfNoWhen = `create constraint trigger events_issue_sessions_updated after update of issue_key, actor, created_at on events
				deferrable initially deferred for each row execute function events_issue_sessions_updated()`
			earlyReturn = `if (old.issue_key, old.actor, old.created_at) is not distinct from (new.issue_key, new.actor, new.created_at) then return null; end if;`
		)
		// (i) The migrated trigger and function: no counter of issue_sessions moves for a
		// payload-only or a no-op update, and one does for a real one.
		if found := updateSteps(t, ctx, db, false); len(found) > 0 {
			t.Errorf("the migrated trigger's counters: %s", found)
		}
		// (ii) The function-entry check: the migrated trigger's OF list and WHEN clause with a spy in
		// place of the function's body.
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

// readsAnswerMainsRows runs each of this change's four statements with keys, and main's frozen
// text of the same read on main's schema with the arguments main sent it, and says which read's
// rows differ. It also answers how many rows the four reads gave together, so that a test can tell
// an empty comparison from a real one.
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

// openUpdateFixture is a database at the head whose committed events give the update cases
// something to move: a project event with a session actor, a person's event on an issue, the pairs
// (UPD-1, s-x) with events at 10:00 and 12:00 and (UPD-2, s-y) with one at 10:00, and two project
// events with a person's actor, at 09:00 and 13:00, for an event to be moved into a pair from.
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

// recomputeCases runs the three cases of the update trigger on a database openUpdateFixture made,
// each in a transaction of its own with the update trigger immediate:
//
//	(i)   a project event (null issue_key) and a person's event change created_at: no counter of
//	      issue_sessions moves;
//	(ii)  an event moves into a pair, its issue_key set from null and its actor changed from a
//	      person to a session: the pair's row holds main's first time;
//	(iii) an event moves out of a pair, its actor changed from a session to a person and its
//	      issue_key set to null: the old pair's row holds the first time of its other events, or is
//	      gone where none is left.
//
// After each case issue_sessions equals main's group by.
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
	// pair reads the row of a pair inside tx and reports a row that is not what it should be.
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
	// An event that moves into a pair whose own first event is later gives the pair its time, and
	// one that moves into a pair that has no row gives it a row.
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
	// An event that moves out of a pair leaves the first time of the pair's other events, and a
	// pair whose only event moves out has no row.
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
	if !strings.Contains(found.String(), "SQLSTATE 23502") {
		t.Errorf("the control fails case (i) with %q, want a not null violation (SQLSTATE 23502)", found)
	}
}

// deleteScenario seeds two projects and deletes events from the table's database in the three ways
// the delete trigger must keep issue_sessions equal to events through: the oldest event of a pair of
// several, an insert and a delete of one event in one transaction, and the statement of
// evals/independent/read_test.go:18, which names no table but events and issues. It answers what
// differs from main.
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

	// The oldest event of a pair of several: the row's first time moves to the second oldest.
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

	// An insert and a delete in one transaction leave no row of the new pair.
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

	// evals/independent/read_test.go:18's own delete, which names no table but events and issues.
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
// transaction (no row), and the delete of evals/independent/read_test.go:18, which does not name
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

// truncateScenario writes pairs, truncates events as events/reset_test.go:97 does, and writes a
// new log, and answers what differs from main: the table is empty after the truncate, and after the
// new log the table equals main's group by and the reads answer main's rows.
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

// issueSessionsFillRowMigration is the version of the fill-row migration, and fillRowCondition the
// condition of its insert, which the controls replace.
const (
	issueSessionsFillRowMigration = 20261204124952
	fillRowCondition              = "where exists (select from public.events)"
)

// applyFillRow applies the fill-row migration to db, which is migrated through the trigger
// migration: the migration itself where condition is nil, and otherwise the text of the migration
// (store.MigrationText) with its condition replaced by condition(emptyAtTriggers), where
// emptyAtTriggers says whether events was empty when the triggers were installed.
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

// progressRow answers how many rows issue_sessions_fill holds and whether every one of them has
// both cursor columns null.
func progressRow(t *testing.T, ctx context.Context, q sqlRunner) (rows int, notStarted bool) {
	t.Helper()
	if err := q.QueryRow(ctx, `select count(*), coalesce(bool_and(issue_key is null and seq is null), true) from issue_sessions_fill`).Scan(&rows, &notStarted); err != nil {
		t.Fatalf("read the progress row: %v", err)
	}
	return rows, notStarted
}

// emptyLogCases are the three cases of TestAnEmptyLogOwesNoFill. Each brings a database from before
// this change through the trigger migration, and then applies the fill-row migration with condition
// (applyFillRow: the migration itself where condition is nil). It answers what is wrong with the
// progress row or the table, each finding named by its case and then its check.
var emptyLogCases = []struct {
	name string
	run  func(t *testing.T, ctx context.Context, condition func(bool) string) findings
}{
	{"case (i)", func(t *testing.T, ctx context.Context, condition func(bool) string) findings {
		// A database migrated through the fill row with no event owes no fill, and a first
		// session event writes its pair through the trigger.
		var found findings
		db := openBeforeIssueSessions(t)
		keys := seedIssues(t, ctx, db.Pool, "EMP", 1)
		if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
			t.Fatalf("migrate through the triggers: %v", err)
		}
		applyFillRow(t, ctx, db, condition, true)
		if rows, _ := progressRow(t, ctx, db.Pool); rows != 0 {
			found.addf("case (i): progress row: issue_sessions_fill holds %d rows on an empty log, want none", rows)
		}
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(9))
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 1 {
			found.addf("case (i): trigger: the first session event left %d pairs, want 1", n)
		}
		if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
			found.addf("case (i): trigger: issue_sessions differs from main's group by: %s", diff)
		}
		return found
	}},
	{"case (ii)", func(t *testing.T, ctx context.Context, condition func(bool) string) findings {
		// A database given one session event before the triggers, then migrated, owes a fill: the
		// fill-row migration writes its row with both cursor columns null, and no migration writes
		// the event's pair.
		var found findings
		db := openBeforeIssueSessions(t)
		keys := seedIssues(t, ctx, db.Pool, "EMP", 1)
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(9))
		if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
			t.Fatalf("migrate through the triggers: %v", err)
		}
		applyFillRow(t, ctx, db, condition, false)
		if rows, notStarted := progressRow(t, ctx, db.Pool); rows != 1 || !notStarted {
			found.addf("case (ii): progress row: issue_sessions_fill holds %d rows (every cursor column null: %t), want one with both cursor columns null", rows, notStarted)
		}
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 0 {
			found.addf("case (ii): pairs: issue_sessions holds %d pairs of the event logged before the triggers, want none", n)
		}
		return found
	}},
	{"case (iii)", func(t *testing.T, ctx context.Context, condition func(bool) string) findings {
		// The interval between the triggers and the fill-row migration: a session event committed on
		// an empty log, after the triggers and before the fill-row migration, is in the table
		// already, and the migration still owes a fill, since the log holds a row when it runs.
		var found findings
		db := openBeforeIssueSessions(t)
		keys := seedIssues(t, ctx, db.Pool, "EMP", 1)
		if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
			t.Fatalf("migrate through the triggers: %v", err)
		}
		mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("s1"), after(9))
		if n := countOf(t, ctx, db.Pool, `select count(*) from issue_sessions`); n != 1 {
			found.addf("case (iii): trigger: the trigger left %d pairs for the committed event, want 1", n)
		}
		applyFillRow(t, ctx, db, condition, true)
		if rows, notStarted := progressRow(t, ctx, db.Pool); rows != 1 || !notStarted {
			found.addf("case (iii): progress row: issue_sessions_fill holds %d rows (every cursor column null: %t), want one with both cursor columns null", rows, notStarted)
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
//	      issue_sessions_fill holds one row with both cursor columns null, and issue_sessions holds no
//	      pair;
//	(iii) migrated through the trigger migration on an empty log, given one committed session event
//	      (the trigger wrote its pair), then migrated through the fill row: that migration still
//	      writes the row with both cursor columns null, which shows it checks the log when it runs
//	      and not when the triggers are made.
//
// The head that the tree's runner migrates in one go on an empty log does as (i) does.
//
// Controls, each a run of the migration's own text with its condition replaced, and each required
// to fail the checks its defect must and to pass every other: a migration that writes its row
// unconditionally fails (i)'s progress row; one that writes no row fails the progress row of (ii)
// and of (iii); one that holds a check recorded when the triggers were installed on an empty log
// fails (iii)'s progress row.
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
	// The head that the tree's runner migrates in one go on an empty log owes no fill either, and
	// its triggers write the pair of its first session event.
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
		// fails and spares are the checks, by the start of their findings, that the control must
		// fail and must pass.
		fails, spares []string
	}{
		{
			"a fill-row migration that writes its row unconditionally", func(bool) string { return "where true" },
			[]string{"case (i): progress row"}, []string{"case (i): trigger", "case (ii)", "case (iii)"},
		},
		{
			"a fill-row migration that writes no row", func(bool) string { return "where false" },
			[]string{"case (ii): progress row", "case (iii): progress row"}, []string{"case (i)", "case (ii): pairs", "case (iii): trigger"},
		},
		{
			"a fill-row migration that holds a check recorded when the triggers were installed on an empty log",
			func(emptyAtTriggers bool) string { return fmt.Sprintf("where %t", !emptyAtTriggers) },
			[]string{"case (iii): progress row"}, []string{"case (i)", "case (ii)", "case (iii): trigger"},
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			byCase := make([]findings, len(emptyLogCases))
			t.Run("cases", func(t *testing.T) {
				for i, c := range emptyLogCases {
					t.Run(c.name, func(t *testing.T) {
						t.Parallel()
						byCase[i] = c.run(t, testwait.Context(t), control.condition)
					})
				}
			})
			var all findings
			for _, found := range byCase {
				all = append(all, found...)
			}
			requireControlFails(t, control.name, all, control.fails...)
			requireControlSpares(t, control.name, all, control.spares...)
		})
	}
}
