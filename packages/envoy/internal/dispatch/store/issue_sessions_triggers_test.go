package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate/sqlstatetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type pairQueryer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type pairFindings []string

func (f *pairFindings) addf(format string, args ...any) {
	*f = append(*f, fmt.Sprintf(format, args...))
}

func (f pairFindings) has(prefix string) bool {
	for _, line := range f {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func (f pairFindings) String() string { return strings.Join(f, "; ") }

func requirePairControlFails(t *testing.T, name string, found pairFindings, want ...string) {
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

func requirePairControlSpares(t *testing.T, name string, found pairFindings, spared ...string) {
	t.Helper()
	for _, prefix := range spared {
		if found.has(prefix) {
			t.Errorf("control %q fails the checks %q, including the one that starts %q, which its defect must not fail", name, found, prefix)
		}
	}
}

func pairExec(t *testing.T, ctx context.Context, q pairQueryer, what, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func pairHour(hour int) time.Time { return time.Date(2026, 11, 11, hour, 0, 0, 0, time.UTC) }

const pairPersonActor = `{"kind":"user","id":"alice"}`

func pairSessionActor(id string) string { return fmt.Sprintf(`{"kind":"session","id":%q}`, id) }

func insertPairIssueEvent(ctx context.Context, q pairQueryer, issue string, seq int, actor string, at time.Time) error {
	_, err := q.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)`, issue, seq, actor, at)
	return err
}

func insertPairProjectEvent(ctx context.Context, q pairQueryer, project string, seq int, actor string, at time.Time) error {
	_, err := q.Exec(ctx, `
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)`, project, seq, actor, at)
	return err
}

func pairsDiff(t *testing.T, ctx context.Context, q pairQueryer) string {
	t.Helper()
	var extra, missing int
	if err := q.QueryRow(ctx, `
		with stored as (select issue_key, session_id, first_at from issue_sessions),
		     logged as (select issue_key, actor->>'id', min(created_at) from events
		                 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		                 group by 1, 2)
		select (select count(*) from (table stored except all table logged) s),
		       (select count(*) from (table logged except all table stored) l)`).Scan(&extra, &missing); err != nil {
		t.Fatalf("compare issue_sessions with events: %v", err)
	}
	if extra == 0 && missing == 0 {
		return ""
	}
	return fmt.Sprintf("it holds %d rows that events does not give, and lacks %d that events gives", extra, missing)
}

func pairAt(ctx context.Context, q pairQueryer, issue, session string) (time.Time, bool, error) {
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

func (f *pairFindings) requirePair(t *testing.T, ctx context.Context, q pairQueryer, label, issue, session string, want time.Time) {
	t.Helper()
	got, present, err := pairAt(ctx, q, issue, session)
	if err != nil {
		t.Fatalf("%s: read the row of (%s, %s): %v", label, issue, session, err)
	}
	if !present || !got.Equal(want) {
		f.addf("%s: the row of (%s, %s) is %v (present %t), want %v", label, issue, session, got, present, want)
	}
}

func (f *pairFindings) requireNoPair(t *testing.T, ctx context.Context, q pairQueryer, label, issue, session string) {
	t.Helper()
	got, present, err := pairAt(ctx, q, issue, session)
	if err != nil {
		t.Fatalf("%s: read the row of (%s, %s): %v", label, issue, session, err)
	}
	if present {
		f.addf("%s: the row of (%s, %s) is %v, want none", label, issue, session, got)
	}
}

type pairTableCounters struct {
	seqScan, idxScan, idxTupFetch, inserted, updated, deleted int64
}

func (c pairTableCounters) minus(o pairTableCounters) pairTableCounters {
	return pairTableCounters{
		seqScan: c.seqScan - o.seqScan, idxScan: c.idxScan - o.idxScan, idxTupFetch: c.idxTupFetch - o.idxTupFetch,
		inserted: c.inserted - o.inserted, updated: c.updated - o.updated, deleted: c.deleted - o.deleted,
	}
}

func (c pairTableCounters) writes() int64 { return c.inserted + c.updated + c.deleted }

func (c pairTableCounters) String() string {
	return fmt.Sprintf("seq_scan=%d idx_scan=%d idx_tup_fetch=%d n_tup_ins=%d n_tup_upd=%d n_tup_del=%d",
		c.seqScan, c.idxScan, c.idxTupFetch, c.inserted, c.updated, c.deleted)
}

func readPairTableCounters(t *testing.T, ctx context.Context, tx pgx.Tx) pairTableCounters {
	t.Helper()
	var c pairTableCounters
	if err := tx.QueryRow(ctx, `
		select coalesce(seq_scan, 0), coalesce(idx_scan, 0), coalesce(idx_tup_fetch, 0),
		       coalesce(n_tup_ins, 0), coalesce(n_tup_upd, 0), coalesce(n_tup_del, 0)
		  from pg_stat_xact_user_tables
		 where schemaname = 'public' and relname = 'issue_sessions'`).
		Scan(&c.seqScan, &c.idxScan, &c.idxTupFetch, &c.inserted, &c.updated, &c.deleted); err != nil {
		t.Fatalf("read the counters of issue_sessions: %v", err)
	}
	return c
}

const (
	pairTriggersImmediate = `set constraints events_issue_sessions_inserted, events_issue_sessions_updated, events_issue_sessions_deleted immediate`
	pairGuardedUpsert     = `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < public.issue_sessions.first_at;`
	pairUpdateSpy = `perform set_config('test.upd_entered', (coalesce(nullif(current_setting('test.upd_entered', true), ''), '0')::int + 1)::text, true);`
)

func pairInsertFunction(declare, body string) string {
	return "create or replace function events_issue_sessions_inserted() returns trigger language plpgsql as $$\n" +
		declare + "\nbegin\n" + body + "\nreturn null;\nend;\n$$"
}

func pairUpdateFunction(body string) string {
	return "create or replace function events_issue_sessions_updated() returns trigger language plpgsql as $$\nbegin\n" +
		pairUpdateSpy + "\n" + body + "\nreturn null;\nend;\n$$"
}

func pairInsertPath(t *testing.T, ctx context.Context, db *store.Store, replaceFunction string) pairFindings {
	t.Helper()
	var found pairFindings
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the insert path's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if replaceFunction != "" {
		pairExec(t, ctx, tx, "replace the insert trigger's function", replaceFunction)
	}
	pairExec(t, ctx, tx, "set the row triggers immediate", pairTriggersImmediate)
	last := readPairTableCounters(t, ctx, tx)
	step := func(label string, write func() error) (pairTableCounters, bool) {
		t.Helper()
		if err := write(); err != nil {
			found.addf("%s: %v", label, err)
			return pairTableCounters{}, false
		}
		now := readPairTableCounters(t, ctx, tx)
		delta := now.minus(last)
		last = now
		return delta, true
	}

	const issue, session = "TRG-1", "s1"
	delta, ok := step("first event", func() error { return insertPairIssueEvent(ctx, tx, issue, 1, pairSessionActor(session), pairHour(10)) })
	if !ok {
		return found
	}
	if delta.seqScan != 0 || delta.idxScan != 1 || delta.idxTupFetch != 0 || delta.inserted != 1 || delta.updated != 0 || delta.deleted != 0 {
		found.addf("first event: %s, want no sequential scan, one index scan that fetches no row, and one row inserted", delta)
	}

	delta, ok = step("session event with no issue_key", func() error { return insertPairProjectEvent(ctx, tx, "TRG", 1, pairSessionActor(session), pairHour(8)) })
	if !ok {
		return found
	}
	if delta != (pairTableCounters{}) {
		found.addf("session event with no issue_key: %s, want every counter unchanged", delta)
	}

	delta, ok = step("later event", func() error { return insertPairIssueEvent(ctx, tx, issue, 2, pairSessionActor(session), pairHour(11)) })
	if !ok {
		return found
	}
	if delta.seqScan != 0 || delta.idxScan > 1 || delta.idxTupFetch > 1 || delta.writes() != 0 {
		found.addf("later event: %s, want no sequential scan, at most one row fetched through the key, and no row inserted, updated or deleted", delta)
	}

	delta, ok = step("older event", func() error { return insertPairIssueEvent(ctx, tx, issue, 3, pairSessionActor(session), pairHour(9)) })
	if !ok {
		return found
	}
	if delta.seqScan != 0 || delta.idxScan != 1 || delta.idxTupFetch != 1 || delta.inserted != 0 || delta.updated != 1 || delta.deleted != 0 {
		found.addf("older event: %s, want no sequential scan, exactly one row fetched through the key, and exactly one row updated", delta)
	}

	found.requirePair(t, ctx, tx, "answer", issue, session, pairHour(9))
	if diff := pairsDiff(t, ctx, tx); diff != "" {
		found.addf("answer: issue_sessions differs from events: %s", diff)
	}
	return found
}

func pairUpdateSteps(t *testing.T, ctx context.Context, db *store.Store, spied bool, ddl ...string) pairFindings {
	t.Helper()
	var found pairFindings
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the update steps' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range ddl {
		pairExec(t, ctx, tx, "replace the update trigger", statement)
	}
	pairExec(t, ctx, tx, "set the row triggers immediate", pairTriggersImmediate)
	entered := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `select coalesce(nullif(current_setting('test.upd_entered', true), ''), '0')::int`).Scan(&n); err != nil {
			t.Fatalf("read how often the function was entered: %v", err)
		}
		return n
	}
	last, enteredBefore := readPairTableCounters(t, ctx, tx), entered()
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
		now := readPairTableCounters(t, ctx, tx)
		entries := entered() - enteredBefore
		delta := now.minus(last)
		last, enteredBefore = now, enteredBefore+entries
		switch {
		case update.touchesNoPair:
			if delta != (pairTableCounters{}) {
				found.addf("counters on %s: %s, want every counter unchanged", update.what, delta)
			}
			if spied && entries != 0 {
				found.addf("entry on %s: the function was entered %d times, want 0", update.what, entries)
			}
		case spied:
			if entries != 1 {
				found.addf("entry on %s: the function was entered %d times, want 1, which shows the spy sees an entry", update.what, entries)
			}
		case delta == (pairTableCounters{}):
			found.addf("counters on %s: every counter unchanged, want the trigger to run and move one", update.what)
		}
	}
	return found
}

func TestTheIssueSessionsTriggerReadsAndWritesOneRowAnEvent(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	readsWithNoKey := pairInsertFunction("", "perform 1 from public.issue_sessions where first_at < new.created_at limit 1;\n"+pairGuardedUpsert)
	readThenUpdate := pairInsertFunction("declare current_first timestamptz;", `
		select first_at into current_first from public.issue_sessions
		 where issue_key = new.issue_key and session_id = new.actor->>'id';
		if not found then
		  insert into public.issue_sessions (issue_key, session_id, first_at)
		  values (new.issue_key, new.actor->>'id', new.created_at);
		elsif new.created_at < current_first then
		  update public.issue_sessions set first_at = new.created_at
		   where issue_key = new.issue_key and session_id = new.actor->>'id';
		end if;`)
	writesForALaterEvent := pairInsertFunction("", `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do update set first_at = excluded.first_at;`)
	writesTwoRows := pairInsertFunction("", `insert into public.issue_sessions (issue_key, session_id, first_at)
		values (new.issue_key, new.actor->>'id', new.created_at)
		on conflict (issue_key, session_id) do nothing;
		update public.issue_sessions set first_at = least(first_at, new.created_at)
		 where issue_key = new.issue_key and session_id = new.actor->>'id';`)

	t.Run("a first, a later and an older event of a pair", func(t *testing.T) {
		db := store.OpenLatestMigratedTestStore(t)
		seedProjectAndIssues(t, ctx, db, "TRG", "TRG-1")
		if found := pairInsertPath(t, ctx, db, ""); len(found) > 0 {
			t.Errorf("the insert path: %s", found)
		}
		requirePairControlFails(t, "a function that reads issue_sessions with no key", pairInsertPath(t, ctx, db, readsWithNoKey), "first event")
		requirePairControlFails(t, "a trigger that writes two rows for the event", pairInsertPath(t, ctx, db, writesTwoRows), "first event")
		requirePairControlFails(t, "a read-then-update insert trigger", pairInsertPath(t, ctx, db, readThenUpdate), "older event")
		requirePairControlFails(t, "an insert trigger that writes a row for a later event", pairInsertPath(t, ctx, db, writesForALaterEvent), "later event")
	})

	t.Run("a change that touches no pair runs no part of the trigger", func(t *testing.T) {
		db := store.OpenLatestMigratedTestStore(t)
		seedProjectAndIssues(t, ctx, db, "UPD", "UPD-1")
		insertSessionEventRaw(t, ctx, db.Pool, "UPD-1", 1, "s1", pairHour(10))
		if held := readIssueSessions(t, ctx, db); len(held) != 1 {
			t.Fatalf("issue_sessions holds %v after one committed session event, want its one pair", held)
		}
		const (
			dropTrigger       = `drop trigger events_issue_sessions_updated on events`
			triggerNoOfNoWhen = `create constraint trigger events_issue_sessions_updated after update on events
				deferrable initially deferred for each row execute function events_issue_sessions_updated()`
			triggerOfNoWhen = `create constraint trigger events_issue_sessions_updated after update of issue_key, actor, created_at on events
				deferrable initially deferred for each row execute function events_issue_sessions_updated()`
			earlyReturn = `if (old.issue_key, old.actor, old.created_at) is not distinct from (new.issue_key, new.actor, new.created_at) then return null; end if;`
		)
		if found := pairUpdateSteps(t, ctx, db, false); len(found) > 0 {
			t.Errorf("the migrated trigger's counters: %s", found)
		}
		if found := pairUpdateSteps(t, ctx, db, true, pairUpdateFunction("")); len(found) > 0 {
			t.Errorf("the migrated trigger with a spy in place of its function's body: %s", found)
		}
		const (
			nameA = "(a) the guard moved into the function, the OF list and WHEN clause dropped"
			nameB = "(b) the guard moved into the function, the OF list kept and the WHEN clause dropped"
			nameC = "(c) a trigger with neither OF nor WHEN and no early return"
		)
		guardInFunction := pairUpdateFunction(earlyReturn)
		controlA := pairUpdateSteps(t, ctx, db, true, guardInFunction, dropTrigger, triggerNoOfNoWhen)
		requirePairControlFails(t, nameA, controlA, "entry on a payload-only update", "entry on a no-op update")
		requirePairControlSpares(t, nameA, controlA, "counters on")
		controlB := pairUpdateSteps(t, ctx, db, true, guardInFunction, dropTrigger, triggerOfNoWhen)
		requirePairControlFails(t, nameB, controlB, "entry on a no-op update")
		requirePairControlSpares(t, nameB, controlB, "counters on", "entry on a payload-only update")
		controlC := pairUpdateSteps(t, ctx, db, false, dropTrigger, triggerNoOfNoWhen)
		requirePairControlFails(t, nameC, controlC, "counters on a payload-only update", "counters on a no-op update")
	})
}

func openPairUpdateFixture(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	db := store.OpenLatestMigratedTestStore(t)
	seedProjectAndIssues(t, ctx, db, "UPD", "UPD-1", "UPD-2")
	for i, event := range []struct {
		actor string
		at    time.Time
	}{{pairSessionActor("s-proj"), pairHour(5)}, {pairPersonActor, pairHour(9)}, {pairPersonActor, pairHour(13)}} {
		if err := insertPairProjectEvent(ctx, db.Pool, "UPD", i+1, event.actor, event.at); err != nil {
			t.Fatalf("insert project event %d: %v", i+1, err)
		}
	}
	if err := insertPairIssueEvent(ctx, db.Pool, "UPD-1", 1, pairPersonActor, pairHour(6)); err != nil {
		t.Fatalf("insert a person's event of UPD-1: %v", err)
	}
	insertSessionEventRaw(t, ctx, db.Pool, "UPD-1", 2, "s-x", pairHour(10))
	insertSessionEventRaw(t, ctx, db.Pool, "UPD-1", 3, "s-x", pairHour(12))
	insertSessionEventRaw(t, ctx, db.Pool, "UPD-2", 1, "s-y", pairHour(10))
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		t.Fatalf("issue_sessions differs from events before any update: %s", diff)
	}
	return db
}

func pairRecomputeCases(t *testing.T, ctx context.Context, db *store.Store) pairFindings {
	t.Helper()
	var found pairFindings
	run := func(label string, body func(tx pgx.Tx) error) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", label, err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		pairExec(t, ctx, tx, "set the update trigger immediate", `set constraints events_issue_sessions_updated immediate`)
		if err := body(tx); err != nil {
			found.addf("%s: %v", label, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			found.addf("%s: commit: %v", label, err)
			return
		}
		if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
			found.addf("%s: issue_sessions differs from events: %s", label, diff)
		}
	}
	moveIn := func(tx pgx.Tx, issue string, seq int, session string, projectSeq int) error {
		_, err := tx.Exec(ctx, `
			update events set project_key = null, issue_key = $1, seq = $2, actor = $3::jsonb
			 where project_key = 'UPD' and seq = $4`, issue, seq, pairSessionActor(session), projectSeq)
		return err
	}
	moveOut := func(tx pgx.Tx, issue string, seq, projectSeq int) error {
		_, err := tx.Exec(ctx, `
			update events set project_key = 'UPD', issue_key = null, seq = $1, actor = $2::jsonb
			 where issue_key = $3 and seq = $4`, projectSeq, pairPersonActor, issue, seq)
		return err
	}

	run("case (i)", func(tx pgx.Tx) error {
		last := readPairTableCounters(t, ctx, tx)
		for _, update := range []struct{ what, where string }{
			{"a project event's created_at", `project_key = 'UPD' and seq = 1`},
			{"a person's event's created_at", `issue_key = 'UPD-1' and seq = 1`},
		} {
			if _, err := tx.Exec(ctx, `update events set created_at = created_at + interval '1 hour' where `+update.where); err != nil {
				return fmt.Errorf("update %s: %w", update.what, err)
			}
			now := readPairTableCounters(t, ctx, tx)
			if delta := now.minus(last); delta != (pairTableCounters{}) {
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
		found.requirePair(t, ctx, tx, "case (ii)", "UPD-1", "s-x", pairHour(9))
		if err := moveIn(tx, "UPD-2", 10, "s-z", 3); err != nil {
			return err
		}
		found.requirePair(t, ctx, tx, "case (ii)", "UPD-2", "s-z", pairHour(13))
		return nil
	})
	run("case (iii)", func(tx pgx.Tx) error {
		if err := moveOut(tx, "UPD-1", 10, 20); err != nil {
			return err
		}
		found.requirePair(t, ctx, tx, "case (iii)", "UPD-1", "s-x", pairHour(10))
		if err := moveOut(tx, "UPD-2", 1, 21); err != nil {
			return err
		}
		found.requireNoPair(t, ctx, tx, "case (iii)", "UPD-2", "s-y")
		return nil
	})
	run("case (iv)", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update events set actor = $1::jsonb where issue_key = 'UPD-1' and seq = 2`, pairSessionActor("s-w")); err != nil {
			return err
		}
		found.requirePair(t, ctx, tx, "case (iv)", "UPD-1", "s-w", pairHour(10))
		found.requirePair(t, ctx, tx, "case (iv)", "UPD-1", "s-x", pairHour(12))
		return nil
	})
	run("case (v)", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update events set issue_key = 'UPD-2', seq = 11 where issue_key = 'UPD-1' and seq = 3`); err != nil {
			return err
		}
		found.requireNoPair(t, ctx, tx, "case (v)", "UPD-1", "s-x")
		found.requirePair(t, ctx, tx, "case (v)", "UPD-2", "s-x", pairHour(12))
		return nil
	})
	return found
}

func TestAnUpdateOfAnEventRecomputesOnlyThePairsItNames(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	if found := pairRecomputeCases(t, ctx, openPairUpdateFixture(t, ctx)); len(found) > 0 {
		t.Errorf("the update trigger: %s", found)
	}

	db := openPairUpdateFixture(t, ctx)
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
		pairExec(t, ctx, db.Pool, "install the control's update trigger", statement)
	}
	found := pairRecomputeCases(t, ctx, db)
	requirePairControlFails(t, "an update function that recomputes both sides whatever each names", found, "case (i)")
	if !sqlstatetest.InText(found.String(), pgerrcode.NotNullViolation) {
		t.Errorf("the control fails case (i) with %q, want a not null violation (SQLSTATE %s)", found, pgerrcode.NotNullViolation)
	}
}

func TestAPairWrittenTwiceInOneTransactionKeepsTheFirstTimeItCommits(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := store.OpenLatestMigratedTestStore(t)
	seedProjectAndIssues(t, ctx, db, "DEF", "DEF-1")
	moveTo := func(tx pgx.Tx, seq, hour int) error {
		_, err := tx.Exec(ctx, `update events set created_at = $1 where issue_key = 'DEF-1' and seq = $2`, pairHour(hour), seq)
		return err
	}
	var found pairFindings

	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		insertSessionEventRaw(t, ctx, tx, "DEF-1", 1, "s-inserted-first", pairHour(9))
		return moveTo(tx, 1, 10)
	}); err != nil {
		t.Fatalf("insert an event and move its time: %v", err)
	}
	found.requirePair(t, ctx, db.Pool, "insert, then update", "DEF-1", "s-inserted-first", pairHour(10))

	insertSessionEventRaw(t, ctx, db.Pool, "DEF-1", 2, "s-updated-first", pairHour(9))
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := moveTo(tx, 2, 11); err != nil {
			return err
		}
		insertSessionEventRaw(t, ctx, tx, "DEF-1", 3, "s-updated-first", pairHour(12))
		return nil
	}); err != nil {
		t.Fatalf("move an event's time and insert a later one: %v", err)
	}
	found.requirePair(t, ctx, db.Pool, "update, then insert", "DEF-1", "s-updated-first", pairHour(11))
	if len(found) > 0 {
		t.Errorf("two writes of a pair in one transaction: %s", found)
	}
}

func pairDeleteScenario(t *testing.T, ctx context.Context, db *store.Store) pairFindings {
	t.Helper()
	var found pairFindings
	seedProjectAndIssues(t, ctx, db, "DELA", "DELA-1", "DELA-2")
	seedProjectAndIssues(t, ctx, db, "DELB", "DELB-1")
	insertSessionEventRaw(t, ctx, db.Pool, "DELA-1", 1, "s-one", pairHour(9))
	insertSessionEventRaw(t, ctx, db.Pool, "DELA-1", 2, "s-one", pairHour(11))
	insertSessionEventRaw(t, ctx, db.Pool, "DELA-1", 3, "s-two", pairHour(10))
	insertSessionEventRaw(t, ctx, db.Pool, "DELA-2", 1, "s-one", pairHour(12))
	insertSessionEventRaw(t, ctx, db.Pool, "DELB-1", 1, "s-one", pairHour(9))
	insertSessionEventRaw(t, ctx, db.Pool, "DELB-1", 2, "s-three", pairHour(10))
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		t.Fatalf("issue_sessions differs from events before any delete: %s", diff)
	}

	pairExec(t, ctx, db.Pool, "delete the pair's oldest event", `delete from events where issue_key = 'DELA-1' and seq = 1`)
	found.requirePair(t, ctx, db.Pool, "oldest event deleted", "DELA-1", "s-one", pairHour(11))
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("oldest event deleted: issue_sessions differs from events: %s", diff)
	}

	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		insertSessionEventRaw(t, ctx, tx, "DELA-1", 4, "s-insert-delete", pairHour(13))
		_, err := tx.Exec(ctx, `delete from events where issue_key = 'DELA-1' and seq = 4`)
		return err
	}); err != nil {
		t.Fatalf("insert and delete one event in one transaction: %v", err)
	}
	found.requireNoPair(t, ctx, db.Pool, "insert then delete", "DELA-1", "s-insert-delete")
	if diff := pairsDiff(t, ctx, db.Pool); diff != "" {
		found.addf("insert then delete: issue_sessions differs from events: %s", diff)
	}

	pairExec(t, ctx, db.Pool, "delete the events of project DELA", `delete from events e using issues i where e.issue_key = i.key and i.project_key = 'DELA'`)
	want := map[issueSessionKey]time.Time{
		{issue: "DELB-1", session: "s-one"}:   pairHour(9),
		{issue: "DELB-1", session: "s-three"}: pairHour(10),
	}
	if same, diff := sameIssueSessions(readIssueSessions(t, ctx, db), want); !same {
		found.addf("project delete: %s", diff)
	}
	return found
}

func TestDeletingEventsKeepsIssueSessionsEqualToEvents(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	if found := pairDeleteScenario(t, ctx, store.OpenLatestMigratedTestStore(t)); len(found) > 0 {
		t.Errorf("deleting events: %s", found)
	}

	db := store.OpenLatestMigratedTestStore(t)
	pairExec(t, ctx, db.Pool, "drop the delete trigger", `drop trigger events_issue_sessions_deleted on events`)
	requirePairControlFails(t, "events_issue_sessions_deleted dropped", pairDeleteScenario(t, ctx, db),
		"oldest event deleted", "insert then delete", "project delete: ")
}
