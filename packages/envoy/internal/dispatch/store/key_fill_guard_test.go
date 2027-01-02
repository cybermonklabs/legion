//go:build testhooks

package store

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	guardedSource = "guarded_source"
	guardedParent = "guarded_parent"
	guardedChild  = "guarded_child"
	guardedLog    = "guarded_log"
	unkeyGuarded  = `alter table guarded_parent disable trigger user; alter table guarded_child disable trigger user;
		update guarded_parent set project_key = null; update guarded_child set project_key = null;
		alter table guarded_parent enable trigger user; alter table guarded_child enable trigger user;
		delete from key_fills; insert into key_fills (table_name, started_at) values ('guarded_child', now())`
)

func openGuardedFill(t *testing.T, judged map[string]string) (*Store, RowSecurityList) {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `create table guarded_source (id int primary key, project_key text);
		create table guarded_parent (id int primary key, source_id int, note text not null default 'kept', project_key text);
		create table guarded_child (id int primary key, parent_id int, note text not null default 'kept', project_key text);
		create table guarded_log (id int primary key, note text not null default 'kept');
		insert into guarded_source values (1, 'ALPHA');
		insert into guarded_parent (id, source_id) select n, 1 from generate_series(1, 3) n;
		insert into guarded_child (id, parent_id) select n, 1 + n % 3 from generate_series(1, 6) n;
		insert into guarded_log (id) values (1)`)
	classes := RowSecurityList{
		guardedSource: {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		guardedParent: {Class: RowSecurityProject, Parents: from{rowOf(guardedSource, "p.id = t.source_id")}, KeyOrder: []string{"id"}, LockOrder: 200},
		guardedChild:  {Class: RowSecurityProject, Parents: from{rowOf(guardedParent, "p.id = t.parent_id")}, KeyOrder: []string{"id"}, LockOrder: 300},
	}
	for name, trigger := range judged {
		entry := classes[name]
		entry.JudgedTriggers = map[string]string{trigger: "planted: it gives the note back as it is"}
		classes[name] = entry
	}
	statements, err := rowSecuritySQL(classes, []string{guardedSource, guardedParent, guardedChild})
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, statements.Stamps)
	changeRow(t, database, unkeyGuarded)
	return database, classes
}

func plantedTrigger(table, when, body string) string {
	return `create function planted() returns trigger language plpgsql as $$ begin ` + body + ` end $$;
		create ` + when + ` on ` + table + ` for each row execute function planted()`
}

func classesThatJudge(table, trigger, reason string) RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	entry := classes[table]
	entry.JudgedTriggers = maps.Clone(entry.JudgedTriggers)
	if entry.JudgedTriggers == nil {
		entry.JudgedTriggers = map[string]string{}
	}
	entry.JudgedTriggers[trigger] = reason
	classes[table] = entry
	return classes
}

func requireStoppedKeyFill(t *testing.T, database *Store, err error, named string) {
	t.Helper()
	if !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), named) {
		t.Errorf("the fill ends with %v, want it to refuse its batch and name %q", err, named)
	}
	var paused bool
	var because string
	var keyed, changed int
	if err := database.Pool.QueryRow(t.Context(), `select paused, coalesce(stopped_because, ''),
		(select count(*) from guarded_parent where project_key is not null) + (select count(*) from guarded_child where project_key is not null),
		(select count(*) from guarded_parent where note <> 'kept') + (select count(*) from guarded_child where note <> 'kept') + (select count(*) from guarded_log where note <> 'kept')
		from key_fill_control`).Scan(&paused, &because, &keyed, &changed); err != nil {
		t.Fatal(err)
	}
	if !paused || !strings.Contains(because, named) {
		t.Errorf("the fill has paused=%t with the reason %q, want it paused with a reason that names %q", paused, because, named)
	}
	if keyed != 0 || changed != 0 {
		t.Errorf("the refused batch left %d rows with a key and %d with another note, want it rolled back", keyed, changed)
	}
}

func requireCleanKeyFill(t *testing.T, database *Store, classes RowSecurityList, fills ...keyFill) {
	t.Helper()
	if err := database.fillKeys(t.Context(), discardLog, classes, fills); err != nil {
		t.Fatalf("fill rows whose triggers change nothing else: %v", err)
	}
	contentWant(t, database, `select count(*) filter (where p.project_key = 'ALPHA' and c.project_key = 'ALPHA')::text || ' of ' || count(*)
		from guarded_child c join guarded_parent p on p.id = c.parent_id`, "6 of 6")
}

func TestAKeyFillStopsAtABatchThatChangesMoreThanKeys(t *testing.T) {
	t.Parallel()
	const changeNote = `new.note := 'changed'; return new;`
	const changeLog = `update guarded_log set note = 'changed'; return null;`
	for _, planted := range []struct {
		name, statement, named string
		judged                 map[string]string
	}{
		{"a table that takes no key from the batch's", plantedTrigger(guardedParent, "trigger planted after update", changeLog), guardedLog, nil},
		{"one more row of a table that the batch passes keys to", plantedTrigger(guardedParent, "trigger planted after update",
			`if new.id = 1 then update guarded_child set note = note where id = 6; end if; return null;`), guardedChild, nil},
		{"the batch's own row a second time", plantedTrigger(guardedParent, "trigger planted after update",
			`if pg_trigger_depth() = 1 then update guarded_parent set note = 'changed' where id = new.id; end if; return null;`), guardedParent, nil},
		{"another column of the batch's row", plantedTrigger(guardedParent, "trigger planted before update", changeNote), "planted of " + guardedParent, nil},
		{"another column of the batch's row, by a judged trigger", plantedTrigger(guardedParent, "trigger planted before update", changeNote),
			guardedParent + " (another column of at least 3 rows)", map[string]string{guardedParent: "planted"}},
		{"another column of a row that is passed a key", plantedTrigger(guardedChild, "trigger planted before update of project_key", changeNote), "planted of " + guardedChild, nil},
		{"another column of a row that is passed a key, by a judged trigger", plantedTrigger(guardedChild, "trigger planted before update", changeNote),
			guardedChild + " (another column of at least ", map[string]string{guardedChild: "planted"}},
		{"another table at the commit", plantedTrigger(guardedParent, "constraint trigger planted after update", changeLog), guardedLog, nil},
	} {
		t.Run(planted.name, func(t *testing.T) {
			t.Parallel()
			database, classes := openGuardedFill(t, planted.judged)
			statement := strings.Replace(planted.statement, "on "+guardedParent+" for each row", "on "+guardedParent+" deferrable initially deferred for each row", 1)
			if !strings.Contains(planted.statement, "constraint trigger") {
				statement = planted.statement
			}
			changeRow(t, database, statement)
			requireStoppedKeyFill(t, database, database.fillKeys(t.Context(), discardLog, classes, []keyFill{{table: guardedParent}, {table: guardedChild}}), planted.named)
		})
	}
}

func TestAKeyFillRefusesAPostgresThatCountsNothing(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["track_counts"] = "off"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uncounted := &Store{Pool: NewPool(pool)}
	requireStoppedKeyFill(t, database, uncounted.fillKeys(t.Context(), discardLog, classes, []keyFill{{table: guardedParent}}), "track_counts is off, so PostgreSQL does not count what a batch of "+guardedParent)
}

func TestAKeyFillStopsAtATriggerThatComesBetweenTwoBatches(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	planted := false
	around := func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		var filled int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(sum(filled), 0)::bigint from key_fills where table_name = $1`, guardedParent).Scan(&filled); err != nil {
			t.Error(err)
		}
		if filled != 0 && !planted {
			planted = true
			changeRow(t, database, plantedTrigger(guardedParent, "trigger planted before update", `return new;`))
		}
		return done, err
	}
	err := database.fillKeys(t.Context(), discardLog, classes, []keyFill{{table: guardedParent, around: around}})
	if !planted || !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), "planted of "+guardedParent) {
		t.Errorf("the trigger was planted=%t after the first batch and the fill ends with %v, want its next batch refused", planted, err)
	}
}

func TestAKeyFillStopsWhereAJudgedTriggersHelperChangesARow(t *testing.T) {
	t.Parallel()
	for _, table := range []string{guardedParent, guardedChild} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database, classes := openGuardedFill(t, map[string]string{table: "planted"})
			changeRow(t, database, `create function planted_note(note text) returns text language sql as $$ select note $$;
				`+plantedTrigger(table, "trigger planted before update", `new.note := planted_note(new.note); return new;`))
			fills := []keyFill{{table: guardedParent}, {table: guardedChild}}
			requireCleanKeyFill(t, database, classes, fills...)
			changeRow(t, database, unkeyGuarded+`; create or replace function planted_note(note text) returns text language sql as $$ select note || ' changed' $$`)
			requireStoppedKeyFill(t, database, database.fillKeys(t.Context(), discardLog, classes, fills), table+" (another column of at least")
		})
	}
}

func TestAKeyFillPassesOverATriggerOnOtherColumnsAlone(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	changeRow(t, database, plantedTrigger(guardedParent, "trigger planted before update of note, source_id", `new.note := 'changed'; return new;`))
	requireCleanKeyFill(t, database, classes, keyFill{table: guardedParent}, keyFill{table: guardedChild})
	contentWant(t, database, `select count(*)::text from guarded_parent where note <> 'kept'`, "0")
}

func TestAKeyFillCountsOnlyWhatItsOwnTransactionWrote(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	one, _ := singleConnection(t, database)
	batches := 0
	around := func(_ context.Context, batch func() (bool, error)) (bool, error) {
		batches++
		return batch()
	}
	requireCleanKeyFill(t, one, classes, keyFill{table: guardedParent, around: around}, keyFill{table: guardedChild, around: around})
	if batches < 3 {
		t.Fatalf("the fill ran %d batches in one session, want at least three", batches)
	}

	changeRow(t, database, unkeyGuarded)
	guard := classes.guardKeyFill(guardedParent, true)
	statement, err := classes.batchStatement(guardedParent)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update guarded_log set note = note; `+keyFillTableSetting(guardedParent)); err != nil {
			return err
		}
		if err := guard.begin(t.Context(), tx); err != nil {
			return err
		}
		if guard.before[guardedLog].Updated != 1 {
			t.Errorf("the session's earlier write of %s is counted %d times, want 1", guardedLog, guard.before[guardedLog].Updated)
		}
		if err := tx.QueryRow(t.Context(), statement, firstRowPlace, pastRowPlaces).Scan(new(int64), &guard.changed, &guard.strayed); err != nil {
			return err
		}
		return guard.end(t.Context(), tx)
	}); err != nil || guard.changed != 3 {
		t.Errorf("a clean batch of %d rows after another write of its session ends with %v, want 3 rows and no refusal", guard.changed, err)
	}
}

func TestAStoppedKeyFillStartsOnlyOnceItsStopIsCleared(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	changeRow(t, database, plantedTrigger(guardedParent, "trigger planted after update", `update guarded_log set note = 'changed'; return null;`))
	fills := []keyFill{{table: guardedParent}, {table: guardedChild}}
	requireStoppedKeyFill(t, database, database.fillKeys(t.Context(), discardLog, classes, fills), guardedLog)
	const start = `update key_fill_control set paused = false`
	if _, err := database.Pool.Exec(t.Context(), start); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("a start over a stop that nobody cleared answers %v, want a refusal", err)
	}
	var stop string
	if err := database.Pool.QueryRow(t.Context(), `select stopped_because from key_fill_control`).Scan(&stop); err != nil {
		t.Fatal(err)
	}
	if err := database.ClearKeyFillStop(t.Context(), "another stop", "nothing"); err == nil || !strings.Contains(err.Error(), stop) {
		t.Errorf("clearing a stop that does not stand answers %v, want the one that stands", err)
	}
	changeRow(t, database, `drop trigger planted on guarded_parent`)
	if err := database.ClearKeyFillStop(t.Context(), stop, "the planted trigger is gone"); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select paused || ' ' || coalesce(stopped_because, 'no stop') || ' ' || last_repair from key_fill_control`, "true no stop "+stop+"\nRepaired: the planted trigger is gone")
	if err := database.ClearKeyFillStop(t.Context(), stop, "again"); err == nil {
		t.Error("a second clearing finds a stop, want none")
	}
	changeRow(t, database, start)
	requireCleanKeyFill(t, database, classes, fills...)
}

type keyFillTraceCallKey struct{}

type keyFillTraceCall struct {
	statement string
	started   time.Time
}

type keyFillRetryTrace struct {
	mu    sync.Mutex
	lines []string
}

func (*keyFillRetryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, keyFillTraceCallKey{}, keyFillTraceCall{data.SQL, time.Now()})
}

func (trace *keyFillRetryTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.end(ctx, conn, data.Err)
}

func (*keyFillRetryTrace) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, keyFillTraceCallKey{}, keyFillTraceCall{data.SQL, time.Now()})
}

func (trace *keyFillRetryTrace) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	trace.end(ctx, conn, data.Err)
}

func (trace *keyFillRetryTrace) end(ctx context.Context, conn *pgx.Conn, err error) {
	call := ctx.Value(keyFillTraceCallKey{}).(keyFillTraceCall)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.lines = append(trace.lines, fmt.Sprintf("backend %d in %v: %s: %v", conn.PgConn().PID(),
		time.Since(call.started), strings.Join(strings.Fields(call.statement), " "), err))
}

func (trace *keyFillRetryTrace) report(t *testing.T) {
	t.Helper()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	for _, line := range trace.lines {
		t.Log(line)
	}
}

func TestAKeyFillStopsAtAStepThatFailsAtEveryTry(t *testing.T) {
	t.Parallel()
	const cancelOnce = "control: a row error after a query cancellation"
	for _, step := range []struct {
		name, statement, stopped string
		tries                    int
	}{
		{"a column that is not there", `select no_such_column, 0, 0 from guarded_parent where ctid >= $1::tid and ctid < $2::tid`,
			`the key fill cannot run its step guarded_parent: SQLSTATE 42703: column "no_such_column" does not exist`, 3},
		{"a value that quotes a row", `select fail_step('invalid_text_representation'), 0, 0 where $1::tid < $2::tid`, "the key fill cannot run its step guarded_parent: SQLSTATE 22P02", 3},
		{cancelOnce, `select fail_step(case when nextval('key_fill_attempt') = 1 then 'query_canceled' else 'invalid_text_representation' end), 0, 0 where $1::tid < $2::tid`, "the key fill cannot run its step guarded_parent: SQLSTATE 22P02", 3},
		{"control: a full disk", `select fail_step('disk_full'), 0, 0 where $1::tid < $2::tid`, "", 1},
		{"control: a deadlock", `select fail_step('deadlock_detected'), 0, 0 where $1::tid < $2::tid`, "", 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			database, classes := openGuardedFill(t, nil)
			clock := clocktest.New(time.Unix(0, 0))
			clock.MoveAtEachArm(t)
			database.locking.Clock = clock
			changeRow(t, database, `create function fail_step(state text) returns bigint language plpgsql as $$
				begin raise exception 'the words of a row' using errcode = state; end $$`)
			if step.name == cancelOnce {
				changeRow(t, database, `create sequence key_fill_attempt`)
			}
			var trace keyFillRetryTrace
			config := database.Pool.Config()
			config.ConnConfig.Tracer = &trace
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			database.Pool.pool.Close()
			database.Pool.pool = pool
			var deadlockTimeout string
			if err := database.Pool.QueryRow(t.Context(), `show deadlock_timeout`).Scan(&deadlockTimeout); err != nil {
				t.Fatal(err)
			}
			t.Logf("PostgreSQL deadlock_timeout: %s", deadlockTimeout)
			tries := 0
			var failures []error
			around := func(_ context.Context, batch func() (bool, error)) (bool, error) {
				done, err := batch()
				if err != nil {
					tries++
					failures = append(failures, err)
				}
				return done, err
			}
			err = database.fillKeys(t.Context(), discardLog, classes, []keyFill{{table: guardedParent, statement: step.statement, around: around}, {table: guardedChild}})
			for i, failed := range failures {
				t.Logf("failed attempt %d: %v", i+1, failed)
			}
			if tries != step.tries || step.name == cancelOnce {
				trace.report(t)
			}
			if err == nil || tries != step.tries {
				t.Errorf("the fill ends with %v after %d tries of the step, want an error after %d", err, tries, step.tries)
			}
			contentWant(t, database, `select paused || ' ' || coalesce(stopped_because, '') from key_fill_control`, fmt.Sprintf("%t %s", step.stopped != "", step.stopped))
			contentWant(t, database, `select (count(*) filter (where done_at is not null))::text from key_fills where table_name = 'guarded_child'`, "0")
		})
	}
}

// TestEveryStatementOfTheKeyFillCanBePlanned: a statement that names what a table does not have fails at every try, and a
// step over an empty table in a test never runs it.
func TestEveryStatementOfTheKeyFillCanBePlanned(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	planned := 0
	plan := func(step, statement string) {
		t.Helper()
		if statement == "" {
			return
		}
		planned++
		if _, err := database.Pool.Exec(t.Context(), `explain (generic_plan) `+statement); err != nil {
			t.Errorf("the step %s cannot run a statement: %v\n%s", step, err, statement)
		}
	}
	for _, fill := range rowSecurityKeyFills() {
		step, own := cmp.Or(fill.progress, fill.table), fill
		own.over = cmp.Or(fill.over, fill.table)
		if fill.statement == "" && fill.places == "" {
			statement, err := RowSecurityClasses.batchStatement(fill.table)
			if err != nil {
				t.Fatal(err)
			}
			follow, _, err := RowSecurityClasses.followers(fill.table)
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{statement, follow.walk, follow.fill, follow.next} {
				plan(step, statement)
			}
		}
		for _, statement := range []string{fill.statement, fill.places, fill.firstUses} {
			plan(step, statement)
		}
		if fill.unsourced != "" {
			plan(step, own.countUnsourced())
		}
		for _, table := range fill.counts {
			plan(step, keyFill{over: table, unsourced: RowSecurityClasses.unsourcedRow(table)}.countUnsourced())
		}
	}
	plan("agent_sessions_projects", findSessionPlaces)
	plan("agent_sessions_projects", placeFoundSessions)
	if steps := len(rowSecurityKeyFills()); planned < steps {
		t.Errorf("PostgreSQL planned %d statements for %d steps, want at least one for each", planned, steps)
	}
}

func openGuardedCatalog(t *testing.T) oldCatalog {
	t.Helper()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, `alter table comment_list_marks enable always trigger comment_list_marks_guard;
		alter table comment_watermarks enable always trigger comment_watermarks_guard`)
	return catalog
}

// TestADirectFillCountsEveryRowOfItsTable: a direct fill has half the server's deadlock_timeout for its whole
// transaction, which a busy machine can use up in any statement, so it gets the tries that the key fill gives a row.
func TestADirectFillCountsEveryRowOfItsTable(t *testing.T) {
	t.Parallel()
	catalog := openGuardedCatalog(t)
	direct := map[string]bool{}
	for _, fill := range rowSecurityKeyFills() {
		name := fill.table
		if direct[name] || !slices.Contains(catalog.tables, name) {
			continue
		}
		direct[name] = true
		t.Run(name, func(t *testing.T) {
			columns := RowSecurityClasses.KeyColumns(name)
			if len(columns) == 0 {
				t.Fatalf("the filled table %s has no key columns", name)
			}
			table := pgx.Identifier{"public", name}.Sanitize()
			var stored int64
			if err := catalog.database.Pool.QueryRow(t.Context(), `select count(*) from `+table).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored == 0 {
				t.Fatalf("%s has no stored row for its direct fill", name)
			}
			before := rowSecurityContentRows(t, catalog.database, []string{name})[name]
			guard := RowSecurityClasses.guardKeyFill(name, true)
			fillDirectly := func() error {
				return catalog.database.fillBriefly(t.Context(), guard, func(tx pgx.Tx) error {
					if _, err := tx.Exec(t.Context(), keyFillTableSetting(name)); err != nil {
						return err
					}
					column := pgx.Identifier{columns[0]}.Sanitize()
					changed, err := tx.Exec(t.Context(), `update `+table+` set `+column+` = `+column)
					guard.changed = changed.RowsAffected()
					return err
				})
			}
			var tries rowTries
			err := fillDirectly()
			for ReadSQLState(err).Is(keyFillRanOut...) && tries.again(err) {
				t.Logf("the direct fill of %s ran out of time and starts again: %v", name, err)
				if err := catalog.database.clk().Sleep(t.Context(), keyFillPause); err != nil {
					t.Fatal(err)
				}
				err = fillDirectly()
			}
			if err != nil {
				t.Fatalf("the direct fill of %s: %v", name, err)
			}
			if guard.changed != stored {
				t.Errorf("the direct fill of %s counted %d rows, want the %d that are stored", name, guard.changed, stored)
			}
			if after := rowSecurityContentRows(t, catalog.database, []string{name})[name]; after != before {
				t.Errorf("the direct fill changed non-key columns of %s\nbefore: %s\nafter: %s", name, before, after)
			}
		})
	}
	for _, name := range []string{"comment_list_marks", "comment_watermarks"} {
		if !direct[name] {
			t.Errorf("no seeded row exercised the direct fill of %s", name)
		}
	}
}

func TestTheKeysThatAFillPassesOnAreCountedInEveryTablePart1(t *testing.T) {
	theKeysThatAFillPassesOnAreCounted(t, 0)
}

func TestTheKeysThatAFillPassesOnAreCountedInEveryTablePart2(t *testing.T) {
	theKeysThatAFillPassesOnAreCounted(t, 1)
}

// theKeysThatAFillPassesOnAreCounted takes the keys from every second table of the catalog, one after another, while the
// fills of all others have ended, so the fill of that table passes its keys on wherever its propagation writes.
func theKeysThatAFillPassesOnAreCounted(t *testing.T, part int) {
	t.Parallel()
	catalog := openGuardedCatalog(t)
	for place, fill := range rowSecurityKeyFills() {
		if place%2 != part || catalog.unkey[fill.table] == "" || fill.over != "" || fill.places != "" {
			continue
		}
		if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, func(tx pgx.Tx) error {
			return inReplicaRole(t.Context(), tx, catalog.unkey[fill.table], `delete from public.key_fills where table_name = '`+cmp.Or(fill.progress, fill.table)+`'`)
		}); err != nil {
			t.Fatal(err)
		}
		if err := catalog.database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Error(err)
		}
	}
}

func TestAFillCountsSeveralRowsBelowSeveralSources(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		select ('b1000000-0000-4000-8000-00000000000' || n)::uuid, 'KEYCASE-1', 'SEEDA', 'several-' || n, 'Several', 'doc', '{"kind":"user","id":"carol"}' from generate_series(1, 2) n`)
	const below = ` from artifacts, generate_series(1, 2) n where slug like 'several-%'`
	contentExec(t, database, `insert into doc_retired_clients (artifact_id, client) select id, n`+below)
	contentExec(t, database, `insert into comment_list_marks (artifact_id, comment_id, seq) select id, gen_random_uuid(), n`+below)
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) values ('doc_retired_clients', now(), now()), ('comment_list_marks', now(), now())`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update public.artifacts set `+strings.Join(RowSecurityClasses.KeyColumns("artifacts"), " = null, ")+` = null where slug like 'several-%'`)
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: "artifacts"}}); err != nil {
		t.Fatalf("fill two documents that pass their keys to two rows each in two tables: %v", err)
	}
	for _, table := range []string{"doc_retired_clients", "comment_list_marks"} {
		contentWant(t, database, `select count(*)::text from `+table+` t join artifacts p on p.id = t.artifact_id and p.xmin = t.xmin where p.subject_project = 'SEEDA'`, "4")
	}
}

// TestASecondPassOfEveryStepWritesNothing: a step that writes a row whose keys are right finds it again in each pass and
// never ends. The step of the places counts the sessions that it looks at, so its number says nothing here.
func TestASecondPassOfEveryStepWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	catalog := openOldCatalog(t)
	for _, fill := range rowSecurityKeyFills() {
		step := cmp.Or(fill.progress, fill.table)
		changeRow(t, catalog.database, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0 where table_name = $1`, step)
		if err := catalog.database.fillKeys(ctx, discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Fatalf("the second pass of %s: %v", step, err)
		}
		if record := readKeyFill(t, catalog.database, step); !record.done || record.filled != 0 && fill.places == "" {
			t.Errorf("the second pass of %s reads %+v, want it done with nothing written", step, record)
		}
	}
}

func TestAStepThatWritesTheSameRowsInEachPassIsNamedInTheLog(t *testing.T) {
	t.Parallel()
	for passes, warned := range map[int]bool{2: false, 4: true} {
		t.Run(fmt.Sprintf("%d passes", passes), func(t *testing.T) {
			database, classes := openGuardedFill(t, nil)
			changeRow(t, database, `create sequence passes`)
			var said bytes.Buffer
			log := slog.New(slog.NewTextHandler(&said, nil))
			statement := fmt.Sprintf(`select case when nextval('passes') <= %d then 1 else 0 end, 0, 0 where $1::tid < $2::tid`, passes)
			if err := database.fillKeys(t.Context(), log, classes, []keyFill{{table: guardedParent, statement: statement}}); err != nil {
				t.Fatal(err)
			}
			if named := strings.Contains(said.String(), "it may never end"); named != warned {
				t.Errorf("after %d passes that each write one row the log names the step: %t, want %t:\n%s", passes, named, warned, said.String())
			}
		})
	}
}

func TestAStepThatWritesAColumnOfItsOwnKnowsTheTriggersOnIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, fill := range rowSecurityKeyFills() {
		if len(fill.writes) == 0 {
			continue
		}
		name := pgx.Identifier{"planted_" + fill.progress}.Sanitize()
		changeRow(t, database, `create function `+name+`() returns trigger language plpgsql as $$ begin return new; end $$;
			create trigger `+name+` before update of `+strings.Join(fill.writes, ", ")+` on `+fill.table+` for each row execute function `+name+`()`)
		err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			return RowSecurityClasses.guardKeyFill(fill.table, false, fill.writes...).begin(t.Context(), tx)
		})
		if !errors.Is(err, ErrKeyFillStrayed) || !strings.Contains(err.Error(), "planted_"+fill.progress) {
			t.Errorf("the step %s with an unknown trigger on %v answers %v, want its refusal", fill.progress, fill.writes, err)
		}
	}
}

// TestEveryStepOfTheKeyFillKnowsTheTriggersThatItRuns holds the steps to the schema, so a new trigger is judged with the
// change that brings it and not by the fill in production.
func TestEveryStepOfTheKeyFillKnowsTheTriggersThatItRuns(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	met := map[string]bool{}
	for _, fill := range rowSecurityKeyFills() {
		guard := RowSecurityClasses.guardKeyFill(fill.table, fill.statement == "" && fill.places == "", fill.writes...)
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if err := guard.begin(t.Context(), tx); err != nil {
				return err
			}
			rows, err := tx.Query(t.Context(), triggersBeforeKeys, guard.fed)
			if err != nil {
				return err
			}
			var table, trigger, function string
			_, err = pgx.ForEachRow(rows, []any{&table, &trigger, &function}, func() error {
				met[table+"."+trigger] = true
				return nil
			})
			return err
		}); err != nil {
			t.Errorf("the step over %s: %v", fill.table, err)
		}
	}
	var gone []string
	for name, entry := range RowSecurityClasses {
		for trigger := range entry.JudgedTriggers {
			if entry.installed() && !met[name+"."+trigger] {
				gone = append(gone, name+"."+trigger)
			}
		}
	}
	if slices.Sort(gone); len(gone) != 0 {
		t.Errorf("no step meets these judged triggers any more, so take them out of the class list: %v", gone)
	}
}
