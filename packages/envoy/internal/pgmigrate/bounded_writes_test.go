package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// boundedWritesFixtureSQL is the database the bounded-write census tests judge their rows against.
// tuples is graph_tuples as 20261109013400 creates it, with the unique index on md5(to_id) that an
// attribute's insert names as its conflict target, a unique tag that tuple_tags references, and a
// trigger, tuples_noop, which is not on reviewedTriggers: the census refuses tuples for it unless
// a test reviews it for its own census (tuplesTriggerReviewed). nodes holds a two-column primary
// key, as graph_nodes does, and ruled a rule. Each holds rows, so each is above the one-byte limit
// the tests run the census under (censusOf).
const boundedWritesFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table tuples (
  seq bigserial primary key,
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  at timestamptz not null,
  who jsonb not null,
  source_event bigint not null,
  legacy_source_seq bigint,
  asserted boolean not null default true,
  tag text unique
);
create unique index tuples_once on tuples (from_kind, from_id, kind, to_kind, to_id, source_event, asserted)
  where to_kind <> 'value' and source_event <> 0;
create unique index tuples_value_once on tuples (from_kind, from_id, kind, md5(to_id), source_event, asserted)
  where to_kind = 'value' and source_event <> 0;
create table tuple_tags (id int primary key, tag text references tuples (tag));
create function tuples_noop() returns trigger language plpgsql as $$ begin return null; end $$;
create trigger tuples_noop after insert or update on tuples for each row execute function tuples_noop();
create table nodes (kind text not null, id text not null, state text not null, made_at timestamptz, primary key (kind, id));
create table ruled (id int primary key, note text);
create rule ruled_also as on update to ruled do also select 1;
insert into tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  select 'issue', 'n' || g, 'part_of', 'issue', 'm' || g, now(), '{}', g from generate_series(1, 100) g;
insert into nodes select 'issue', 'n' || g, 'open', now() from generate_series(1, 100) g;
insert into ruled select g, 'x' from generate_series(1, 10) g;
`

// boundedWritesDatabase connects to a database of the test's own, loaded with
// boundedWritesFixtureSQL (fixtureDatabase).
func boundedWritesDatabase(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	return fixtureDatabase(t, ctx, "pgmigrate_bounded", "bounded-write tests", boundedWritesFixtureSQL)
}

// tupleColumns are the columns of tuples an insert of the tests gives, the rest taking their
// defaults.
const tupleColumns = "insert into tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values "

// boundedInsert is an insert into tuples of one literal row, the statement a refused row sets
// beside what refuses it.
const boundedInsert = tupleColumns + "('issue', 's1', 'part_of', 'issue', 't1', '2026-11-21T00:00:00Z', '{}', 1)"

// tableNamed is the census of the table name among entry's tables, ok false where it read none.
func tableNamed(entry MigrationCensus, name string) (TableCensus, bool) {
	for _, table := range entry.Tables {
		if table.Name == name && table.Through == "" {
			return table, true
		}
	}
	return TableCensus{}, false
}

// tuplesTriggerReviewed is reviewedTriggers with the fixture's trigger on tuples added, the list a
// census that admits tuples beside that trigger is given (censusReviewing): tuples_noop returns
// null and reads nothing. The list is that census's own, so a census of another test that runs
// meanwhile still refuses tuples for the trigger.
func tuplesTriggerReviewed() []reviewedTrigger {
	return append(slices.Clone(reviewedTriggers), reviewedTrigger{table: "tuples", trigger: "tuples_noop", bounded: "it returns null and reads no table"})
}

// A table above the limit is admitted for bounded writes, of each shape a seed of a large table
// takes: an insert of literal rows, a constant, a negative one, NULL, a cast of a constant to
// jsonb, now() and current_timestamp among its values; an insert with ON CONFLICT DO NOTHING and
// no target, and one whose target is an expression index's elements and predicate; an update by a
// one-column primary key in (…), by a two-column one (a, b) in ((…), …), by a = … and b = …, and
// by a key cast to the key's own type; and several bounded writes in one migration beside a SET
// LOCAL lock_timeout. Each table is above the one-byte limit, the census admits it with no
// refusal, counts the statements that touch it, names its enabled trigger, which the test reviews
// for its own census (tuplesTriggerReviewed), and the report prints the admission. Each migration
// then runs on the fixture, in a transaction the test rolls back, so no shape admitted here is one
// Postgres refuses.
func TestCensusAdmitsATableAboveTheLimitForEachBoundedWriteShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	reviewed := tuplesTriggerReviewed()
	for _, row := range []struct {
		name, sql, table string
		statements       int
	}{
		{"an insert of literal rows", tupleColumns +
			`('issue', 'a1', 'part_of', 'issue', 'b1', '2026-11-21T00:00:00Z', '{"kind":"person","id":"p1"}'::jsonb, -1),
			('issue', 'a2', 'title', 'value', 'A title', now(), '{}', 2),
			('issue', 'a3', 'status', 'value', 'open', current_timestamp, '{}', 3)`, "tuples", 1},
		{"an insert with on conflict do nothing and no target", tupleColumns +
			"('issue', 'n1', 'part_of', 'issue', 'm1', now(), '{}', 1) on conflict do nothing", "tuples", 1},
		{"an insert with on conflict on an expression index's target and predicate do nothing", tupleColumns +
			"('issue', 'a4', 'title', 'value', 'A title', now(), '{}', 4) on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted) where to_kind = 'value' and source_event <> 0 do nothing", "tuples", 1},
		{"an update by a one-column primary key in a list", "update tuples set asserted = false, legacy_source_seq = 7 where seq in (1, 2, 3)", "tuples", 1},
		{"an update by a two-column primary key in a list of rows", "update nodes as n set state = 'closed', made_at = now() where (kind, id) in (('issue', 'n1'), ('issue', 'n2'))", "nodes", 1},
		{"an update by each column of a two-column primary key", "update nodes set state = 'held' where kind = 'issue' and id = 'n3'", "nodes", 1},
		{"an update by a key cast to the key's type", "update tuples set asserted = true where seq = '5'::bigint", "tuples", 1},
		{"bounded writes beside a set local lock_timeout", "set local lock_timeout = '5s'; " + boundedInsert + "; update tuples set legacy_source_seq = 9 where seq = 4;", "tuples", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			pending := censusReviewing(t, ctx, conn, []string{row.sql}, reviewed)
			entry := pending[0]
			table, ok := tableNamed(entry, row.table)
			if !ok || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("the census read %s as %+v (found %v); want it in the database and above the one-byte limit", row.table, table, ok)
			}
			if entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 || table.BoundedWrites != row.statements {
				t.Fatalf("exemption %q, concurrent index %v, refusals %q, bounded writes %d; want no other exemption, no refusal and %s admitted for %d bounded writes",
					entry.TableSizeExemption, entry.ConcurrentIndex, entry.Refusals, table.BoundedWrites, row.table, row.statements)
			}
			var wantTriggers []string
			if row.table == "tuples" {
				wantTriggers = []string{"tuples_noop"}
			}
			if !slices.Equal(table.Triggers, wantTriggers) {
				t.Errorf("triggers %q, want %q", table.Triggers, wantTriggers)
			}
			var out strings.Builder
			(&Report{VersionTable: "schema_migrations", SchemaVersion: 1, TableLimit: 1, LongTransaction: CensusLongTransaction, Pending: pending}).Write(&out)
			if !strings.Contains(out.String(), "touches "+row.table+": ") || !strings.Contains(out.String(), ", above the 1 bytes limit, admitted for bounded writes: ") {
				t.Errorf("report:\n%s", out.String())
			}
			for _, trigger := range wantTriggers {
				if !strings.Contains(out.String(), trigger) {
					t.Errorf("report lacks enabled trigger %s:\n%s", trigger, out.String())
				}
			}
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "admitted for bounded writes") {
					t.Log(line)
				}
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, row.sql); err != nil {
				t.Fatalf("the admitted migration failed on the fixture: %v", err)
			}
		})
	}
}

// A table absent from both target lookups is not a write of an existing reviewed or triggerless
// table. The extra statements still face the whole-migration rule under the unreviewed fallback.
func TestCensusPreservesOrdinaryBoundedWritesBesideAFutureTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	const future = "create table future_notes (id integer); insert into future_notes (id) values (1); "
	for _, row := range []struct {
		name, sql, table string
	}{
		{"reviewed", boundedInsert, "tuples"},
		{"no triggers", "insert into nodes (kind, id, state) values ('issue', 'future', 'open')", "nodes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sql := future + row.sql
			entry := censusReviewing(t, ctx, conn, []string{sql}, tuplesTriggerReviewed())[0]
			table, found := tableNamed(entry, row.table)
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 1 ||
				entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 {
				t.Fatalf("ordinary bounded-write admission beside a future table was lost: %+v, table %+v", entry, table)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("execute the admitted future-table migration: %v", err)
			}
		})
	}
}

// Earlier catalog-trust and parsed-target invalidation checks needed by the unreviewed proof do
// not take away the established admission beside reviewed bodies or without enabled triggers.
func TestCensusPreservesOrdinaryBoundedWritesAfterEarlierSettingsAndSpellings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	for _, target := range []struct{ name, insert, table string }{
		{"reviewed", boundedInsert, "tuples"},
		{"no triggers", "insert into nodes (kind, id, state) values ('issue', 'future', 'open')", "nodes"},
	} {
		qualified := strings.Replace(target.insert, "into "+target.table, "into public . "+target.table, 1)
		for _, row := range []struct{ name, earlier string }{
			{"earlier session SET", "set work_mem = '1MB'"},
			{"earlier RESET", "reset work_mem"},
			{"earlier qualified bounded insert", qualified},
			{"earlier local setting and qualified bounded insert", "set local work_mem = '1MB'; " + qualified},
		} {
			t.Run(target.name+"/"+row.name, func(t *testing.T) {
				pending := censusReviewing(t, ctx, conn, []string{row.earlier, target.insert}, tuplesTriggerReviewed())
				entry := pending[1]
				table, found := tableNamed(entry, target.table)
				if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 1 ||
					entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 {
					t.Fatalf("ordinary bounded-write admission after an earlier migration was lost: %+v, table %+v", entry, table)
				}
			})
		}
	}
}

func TestCensusKeepsUnreviewedGuardTrustAfterEarlierSettingsAndSpellings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	const insert = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value')"
	const qualified = "insert into public . guarded (id, kind, target) values (3, 'waits_on_person', 'value')"
	control := censusOf(t, ctx, conn, []string{insert})[0]
	if table, found := tableNamed(control, "guarded"); !found || table.BoundedWrites != 1 || len(control.Refusals) != 0 {
		t.Fatalf("the installed guard must admit the insert without the earlier migration: %+v", control)
	}
	for _, row := range []struct{ name, earlier, cause string }{
		{"earlier session SET", "set work_mem = '1MB'", "no trusted catalog"},
		{"earlier RESET", "reset work_mem", "no trusted catalog"},
		{"earlier qualified bounded insert", qualified, "earlier pending migration 0002_row.up.sql"},
		{"earlier local setting and qualified bounded insert", "set local work_mem = '1MB'; " + qualified, "earlier pending migration 0002_row.up.sql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := censusOf(t, ctx, conn, []string{row.earlier, insert})[1]
			table, found := tableNamed(entry, "guarded")
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 ||
				!refusalSays(entry, row.cause) {
				t.Fatalf("the earlier migration must still prevent the unreviewed-trigger proof: %+v, table %+v", entry, table)
			}
		})
	}
}

// Target resolution still works without a trusted migration catalog, but that does not grant
// the catalog-dependent literal forms any trust they lacked before.
func TestCensusKeepsCastAndCallTrustAfterEarlierSessionSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	for _, row := range []struct{ name, sql, table string }{
		{"reviewed cast", strings.Replace(boundedInsert, "'{}'", "'{}'::jsonb", 1), "tuples"},
		{"reviewed call", strings.Replace(boundedInsert, "'2026-11-21T00:00:00Z'", "now()", 1), "tuples"},
		{"triggerless cast", "insert into nodes (kind, id, state, made_at) values ('issue', 'future', 'open', '2026-11-21T00:00:00Z'::timestamptz)", "nodes"},
		{"triggerless call", "insert into nodes (kind, id, state, made_at) values ('issue', 'future', 'open', now())", "nodes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			control := censusReviewing(t, ctx, conn, []string{row.sql}, tuplesTriggerReviewed())[0]
			if table, found := tableNamed(control, row.table); !found || table.BoundedWrites != 1 || len(control.Refusals) != 0 {
				t.Fatalf("the literal must be admitted while its catalog is trusted: %+v", control)
			}
			entry := censusReviewing(t, ctx, conn, []string{"set work_mem = '1MB'", row.sql}, tuplesTriggerReviewed())[1]
			table, found := tableNamed(entry, row.table)
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 || len(entry.Refusals) == 0 {
				t.Fatalf("an earlier setting must still remove cast/call trust: %+v, table %+v", entry, table)
			}
		})
	}
}

func TestCensusRefusesAFutureTableRouteBesideAnUnreviewedGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	const insert = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value')"
	control := censusOf(t, ctx, conn, []string{insert})[0]
	if table, found := tableNamed(control, "guarded"); !found || table.BoundedWrites != 1 || len(control.Refusals) != 0 {
		t.Fatalf("the installed guard must admit the insert without the future-table route: %+v", control)
	}
	entry := censusOf(t, ctx, conn, []string{
		"create table future_notes (id integer); insert into future_notes (id) values (1); " + insert,
	})[0]
	table, found := tableNamed(entry, "guarded")
	if !found || table.BoundedWrites != 0 ||
		!refusalSays(entry, "installed_guard", "statement 2", "unread", "missing from the snapshot") {
		t.Fatalf("the future table must not open an unreviewed-trigger route: %+v, table %+v", entry, table)
	}
}

type nonTableWriteCase struct {
	name, sql string
}

// installNonTableWrites supplies real updatable views and partition routing, plus a loopback
// postgres_fdw relation where the disposable login can install it. The FDW names only this test's
// own database and role, needs no password, and never connects outside its PostgreSQL server.
func installNonTableWrites(t *testing.T, ctx context.Context, conn *pgx.Conn) []nonTableWriteCase {
	t.Helper()
	if _, err := conn.Exec(ctx, `
		create table other_notes (id integer);
		insert into other_notes values (1);
		create view other_notes_view as select id from other_notes;
		create table other_parts (id integer) partition by range (id);
		create table other_part partition of other_parts for values from (0) to (100);
	`); err != nil {
		t.Fatal(err)
	}
	rows := []nonTableWriteCase{
		{"updatable view insert", "insert into other_notes_view (id) values (2)"},
		{"updatable view update", "update other_notes_view set id = 2 where id = 1"},
		{"partitioned table insert", "insert into other_parts (id) values (2)"},
	}
	var canInstallFDW bool
	if err := conn.QueryRow(ctx, `select rolsuper and exists (
		select from pg_available_extensions where name = 'postgres_fdw'
	) from pg_roles where rolname = current_user`).Scan(&canInstallFDW); err != nil {
		t.Fatal(err)
	}
	if !canInstallFDW {
		t.Log("foreign-relation rows require a disposable superuser login and postgres_fdw")
		return rows
	}
	if _, err := conn.Exec(ctx, "create extension if not exists postgres_fdw"); err != nil {
		t.Fatal(err)
	}
	var ddl string
	if err := conn.QueryRow(ctx, `select format($ddl$
		create server census_other foreign data wrapper postgres_fdw
			options (host '127.0.0.1', port %L, dbname %L);
		create user mapping for current_user server census_other
			options (user %L, password_required 'false');
		create foreign table other_foreign (id integer) server census_other
			options (schema_name 'public', table_name 'other_notes');
		$ddl$, current_setting('port'), current_database(), current_user)`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	return append(rows,
		nonTableWriteCase{"foreign table insert", "insert into other_foreign (id) values (2)"},
		nonTableWriteCase{"foreign table update", "update other_foreign set id = 2 where id = 1"})
}

// Eligibility is not identity: writes of unrelated views and routing relations must not be
// attributed to the ordinary table whose bounded write the census is judging.
func TestCensusPreservesOrdinaryBoundedWritesBesideUnrelatedNonTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	rows := installNonTableWrites(t, ctx, conn)
	for _, target := range []struct{ name, insert, table string }{
		{"reviewed", boundedInsert, "tuples"},
		{"no triggers", "insert into nodes (kind, id, state) values ('issue', 'other', 'open')", "nodes"},
	} {
		for _, row := range rows {
			t.Run(target.name+"/"+row.name, func(t *testing.T) {
				sql := row.sql + "; " + target.insert
				entry := censusReviewing(t, ctx, conn, []string{sql}, tuplesTriggerReviewed())[0]
				table, found := tableNamed(entry, target.table)
				if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 1 ||
					entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 {
					t.Fatalf("ordinary admission beside an unrelated non-table was lost: %+v, table %+v", entry, table)
				}
				tx, err := conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatalf("execute the admitted non-table migration: %v", err)
				}
			})
		}
	}
}

func TestCensusKeepsNonTablesOutsideTheUnreviewedFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	rows := installNonTableWrites(t, ctx, conn)
	const insert = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value')"
	control := censusOf(t, ctx, conn, []string{insert})[0]
	if table, found := tableNamed(control, "guarded"); !found || table.BoundedWrites != 1 || len(control.Refusals) != 0 {
		t.Fatalf("the installed guard must admit the insert without the non-table route: %+v", control)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			entry := censusOf(t, ctx, conn, []string{insert + "; " + row.sql})[0]
			table, found := tableNamed(entry, "guarded")
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 ||
				!refusalSays(entry, "installed_guard", "statement 2", "unread", "not a plain table") {
				t.Fatalf("a resolved non-table must still refuse the unreviewed fallback: %+v, table %+v", entry, table)
			}
			tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			statements, parsed := parseStatements(row.sql)
			if !parsed || len(statements) != 1 {
				t.Fatalf("parse the non-table write: %q", row.sql)
			}
			w := &writeReading{c: &classifier{ctx: ctx, census: tx, catalog: tx}}
			targets, err := w.writeTargetOf(statements[0])
			if err != nil || targets.unread || targets.reason != writeTargetNotTable ||
				len(targets.oids) != 1 || targets.oids[0] == 0 {
				t.Fatalf("the non-table identity must be known but ineligible: targets %+v, error %v", targets, err)
			}
			if why, err := w.wholeWrite(statements[0], targets, 0, nil); err != nil || why == "" {
				t.Fatalf("the whole-statement reader must refuse that known non-table: reason %q, error %v", why, err)
			}
			if _, _, ok := writtenRelation(writtenRangeVar(statements[0]), targets, targets.oids[0]); ok {
				t.Fatal("the bounded-write shape check must not admit an ineligible target by its matching OID")
			}
		})
	}
}

// A bounded write after an earlier pending concurrent index build of the same table is admitted:
// the build is one non-unique index, which changes none of the keys, rules, row-level security,
// children and triggers the census judges the write by, so it does not count as a change of the
// table (changedBy), as an alter table does (TestCensusRefusesATableAboveTheLimitForEveryWriteThatIsNotBounded).
// A store's index migration numbered before a type migration of the same release is this case.
func TestCensusAdmitsABoundedWriteAfterAPendingConcurrentIndexOfItsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	reviewed := tuplesTriggerReviewed()
	pending := censusReviewing(t, ctx, conn, []string{
		nonTransactionalMarker + "\ncreate index concurrently if not exists tuples_from_id on tuples (from_id)",
		boundedInsert,
	}, reviewed)
	if !pending[0].ConcurrentIndex || len(pending[0].Refusals) != 0 {
		t.Fatalf("the index build: concurrent index %v, refusals %q; want a concurrent index build the census admits", pending[0].ConcurrentIndex, pending[0].Refusals)
	}
	entry := pending[1]
	table, ok := tableNamed(entry, "tuples")
	if !ok || !table.Exists || table.Bytes <= 1 {
		t.Fatalf("the census read tuples as %+v (found %v); want it in the database and above the one-byte limit", table, ok)
	}
	if len(entry.Refusals) != 0 || table.BoundedWrites != 1 {
		t.Fatalf("the bounded insert after the index build: refusals %q, bounded writes %d; want tuples admitted for 1 bounded write", entry.Refusals, table.BoundedWrites)
	}
}

// A bounded write after an earlier pending migration that only adds a plain column to the same
// table, nullable with no default and no constraint, beside a SET LOCAL lock_timeout, is
// admitted: the column changes none of the keys, rules, row-level security, children and triggers
// the census judges the write by, so it does not count as a change of the table (changedBy). A
// column with a DEFAULT does count: an insert that leaves the column out runs its default for each
// row, as a trigger does, and the census does not read it, so the bounded write after it is
// refused, and the refusal names the earlier migration. The census exempts the earlier migration
// of both rows from the limit as catalog-only, so the default is all that tells them apart.
func TestCensusAdmitsABoundedWriteAfterAPendingPlainColumnOfItsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	reviewed := tuplesTriggerReviewed()
	for _, row := range []struct {
		name, column string
		admitted     bool
	}{
		{"a nullable column with nothing on it", "set local lock_timeout = '5s'; alter table tuples add column extra text", true},
		{"a column with a default", "set local lock_timeout = '5s'; alter table tuples add column extra text default 'x'", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			pending := censusReviewing(t, ctx, conn, []string{row.column, boundedInsert}, reviewed)
			if pending[0].TableSizeExemption != "set and alter table" || len(pending[0].Refusals) != 0 {
				t.Fatalf("the added column: exemption %q, refusals %q; want it exempt as set and alter table, with no refusal", pending[0].TableSizeExemption, pending[0].Refusals)
			}
			entry := pending[1]
			table, ok := tableNamed(entry, "tuples")
			if !ok || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("the census read tuples as %+v (found %v); want it in the database and above the one-byte limit", table, ok)
			}
			if row.admitted {
				if len(entry.Refusals) != 0 || table.BoundedWrites != 1 {
					t.Fatalf("the bounded insert after the added column: refusals %q, bounded writes %d; want tuples admitted for 1 bounded write", entry.Refusals, table.BoundedWrites)
				}
				return
			}
			const says = "and the earlier pending migration 0002_row.up.sql touches tuples with more than bounded writes"
			if table.BoundedWrites != 0 || !refusalSays(entry, "tuples is ", aboveTheLimit, boundedWritesRule, says) {
				t.Fatalf("the bounded insert after the added column: bounded writes %d, refusals %q; want tuples refused on its size, saying %q", table.BoundedWrites, entry.Refusals, says)
			}
			t.Logf("%s: %q", entry.Migration.Name, entry.Refusals)
		})
	}
}

// A bounded write after an earlier pending catalog-only migration that adds, to another table, a
// column and a NOT VALID foreign key referencing the written table's primary key, and a column
// whose REFERENCES names the table alone and so its primary key, is admitted: the earlier
// migration touches the table only as the table its keys reference, each by primary-key columns,
// which an update may not set anyway, and Postgres's triggers for the keys are internal, so it
// does not count as a change of the table (changedBy). A key that references a unique column
// outside the primary key does count, since an update may set such a column, so the bounded write
// after it is refused and the refusal names the earlier migration. A key added with its
// validation is no catalog-only migration, and it counts as it did before the census read keys.
func TestCensusAdmitsABoundedWriteAfterAPendingForeignKeyToItsPrimaryKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	reviewed := tuplesTriggerReviewed()
	for _, row := range []struct {
		name, earlier, exemption string
		admitted                 bool
	}{
		{"not valid keys to the primary key",
			"set local lock_timeout = '5s'; alter table nodes add column tuple_seq bigint, add constraint nodes_tuple foreign key (tuple_seq) references tuples (seq) not valid, add column first_seq bigint references tuples",
			"set and alter table", true},
		{"a not valid key to a unique column outside the primary key",
			"set local lock_timeout = '5s'; alter table nodes add column tuple_tag text, add constraint nodes_tuple_tag foreign key (tuple_tag) references tuples (tag) not valid",
			"set and alter table", false},
		{"a validated key to the primary key",
			"set local lock_timeout = '5s'; alter table nodes add column tuple_seq bigint, add constraint nodes_tuple foreign key (tuple_seq) references tuples (seq)",
			"", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			pending := censusReviewing(t, ctx, conn, []string{row.earlier, boundedInsert}, reviewed)
			if pending[0].TableSizeExemption != row.exemption || row.exemption != "" && len(pending[0].Refusals) != 0 {
				t.Fatalf("the foreign key: exemption %q, refusals %q; want exemption %q, with no refusal where it is exempt", pending[0].TableSizeExemption, pending[0].Refusals, row.exemption)
			}
			entry := pending[1]
			table, ok := tableNamed(entry, "tuples")
			if !ok || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("the census read tuples as %+v (found %v); want it in the database and above the one-byte limit", table, ok)
			}
			if row.admitted {
				if len(entry.Refusals) != 0 || table.BoundedWrites != 1 {
					t.Fatalf("the bounded insert after the foreign key: refusals %q, bounded writes %d; want tuples admitted for 1 bounded write", entry.Refusals, table.BoundedWrites)
				}
				return
			}
			const says = "and the earlier pending migration 0002_row.up.sql touches tuples with more than bounded writes"
			if table.BoundedWrites != 0 || !refusalSays(entry, "tuples is ", aboveTheLimit, boundedWritesRule, says) {
				t.Fatalf("the bounded insert after the foreign key: bounded writes %d, refusals %q; want tuples refused on its size, saying %q", table.BoundedWrites, entry.Refusals, says)
			}
			t.Logf("%s: %q", entry.Migration.Name, entry.Refusals)
		})
	}
}

// A table above the limit stays refused wherever a statement of the migration that touches it is
// no bounded write, and the refusal names the shape that refused it: an insert whose rows a query
// gives, an update with no WHERE, an update by a column outside the primary key, a lock table
// beside a bounded insert, an insert of one row more than BoundedWriteRows, an update that sets a
// column of the primary key or one a foreign key references, an insert of a value that is no
// literal, an upsert, an update by a key compared with a constant that would cast the key, an
// update of a table with a rule, a bounded insert beside a DO block or after the migration's own
// SET of search_path, a bounded insert after an earlier pending migration that changes the table,
// and a bounded insert into a table whose enabled trigger is not on reviewedTriggers. The census
// reads each table above the one-byte limit; a refusal says the size, the rule and why the
// migration's writes are not bounded, and the table is not admitted.
func TestCensusRefusesATableAboveTheLimitForEveryWriteThatIsNotBounded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedWritesDatabase(t, ctx)
	oversized := tupleColumns + strings.Repeat("('issue', 'o', 'part_of', 'issue', 'p', now(), '{}', 1), ", BoundedWriteRows) +
		"('issue', 'o', 'part_of', 'issue', 'p', now(), '{}', 1)"
	for _, row := range []struct {
		name       string
		migrations []string
		table      string
		says       string
	}{
		{"an insert … select", []string{"insert into tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) select from_kind, from_id, 'title', to_kind, to_id, at, who, source_event from tuples where seq = 1"},
			"tuples", "and an insert whose rows come from a query, not from a VALUES list, is not one"},
		{"an update with no where clause", []string{"update tuples set asserted = false"}, "tuples", "and an update with no WHERE clause is not one"},
		{"an update by a column that is not the primary key", []string{"update tuples set asserted = false where from_id = 'n1'"},
			"tuples", "and an update by from_id, which is not its primary key (seq), is not one"},
		{"a lock table beside a bounded insert", []string{"lock table tuples in share row exclusive mode; " + boundedInsert}, "tuples", "and lock table is not one"},
		{"an insert of one row more than the bound", []string{oversized},
			"tuples", fmt.Sprintf("and an insert of %s rows, above the %s a bounded write may hold, is not one", Thousands(BoundedWriteRows+1), Thousands(BoundedWriteRows))},
		{"an update that sets a primary key column", []string{"update tuples set seq = 1000 where seq = 1"}, "tuples", "and an update that sets seq, a column of its primary key (seq), is not one"},
		{"an update that sets a column a foreign key references", []string{"update tuples set tag = 'x' where seq = 1"}, "tuples", "and an update that sets tag, which a foreign key references, is not one"},
		{"an insert of a value that is no literal", []string{tupleColumns + "('issue', 'a', 'part_of', 'issue', 'b', now(), jsonb_build_object('kind', 'person'), 1)"},
			"tuples", "and an insert whose values hold something other than a literal (a constant, a cast of one, a SQL value function or a call of no argument of a pg_catalog function) is not one (row 1, column who)"},
		{"an insert with on conflict do update", []string{boundedInsert + " on conflict (tag) do update set asserted = false"}, "tuples", "and an insert whose ON CONFLICT does anything but DO NOTHING is not one"},
		{"an update by a key compared with a numeric constant", []string{"update tuples set asserted = false where seq = 1.5"},
			"tuples", "and an update whose key values are not literals its primary key's index is searched by"},
		{"an update of a table with a rule", []string{"update ruled set note = 'y' where id = 1"}, "ruled", "and ruled has a rule, which can run any statement in place of a write or beside it"},
		{"a bounded insert beside a DO block", []string{"do $$ begin end $$; " + boundedInsert}, "tuples", "and the migration runs a DO block, and the census cannot read what such a statement changes of the table before the writes run"},
		{"a bounded insert after the migration's own set of search_path", []string{"set local search_path = public; " + boundedInsert},
			"tuples", "and a statement of the migration can change what its names resolve to"},
		{"a bounded insert after an earlier pending migration that alters the table", []string{"alter table tuples enable row level security", boundedInsert},
			"tuples", "and the earlier pending migration 0002_row.up.sql touches tuples with more than bounded writes"},
		{"a bounded insert into a table whose enabled trigger is not on the reviewed list", []string{boundedInsert},
			"tuples", "and tuples has the enabled trigger tuples_noop, which is not on the census's reviewed list (reviewedTriggers)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			pending := censusOf(t, ctx, conn, row.migrations)
			entry := pending[len(pending)-1]
			table, ok := tableNamed(entry, row.table)
			if !ok || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("the census read %s as %+v (found %v); want it in the database and above the one-byte limit", row.table, table, ok)
			}
			if entry.TableSizeExemption != "" || table.BoundedWrites != 0 || !refusalSays(entry, row.table+" is ", aboveTheLimit, boundedWritesRule, row.says) {
				t.Fatalf("exemption %q, bounded writes %d, refusals %q; want %s refused on its size, saying %q", entry.TableSizeExemption, table.BoundedWrites, entry.Refusals, row.table, row.says)
			}
			t.Logf("%s: %q", entry.Migration.Name, entry.Refusals)
		})
	}
}

// graphTuplesFixtureSQL adds to installedGuardDatabase graph_tuples as the store's
// 20261109013400 creates it, with one row, so it is above the one-byte limit the tests run the
// census under, and the question map's three triggers on it as 20261203165025 creates them
// (graphTuplesTriggersSQL). census_notes is an ordinary table of no row and no index, 0 bytes, so
// the census judges no write of it by the bounded-write rule, and census_keyed one whose primary
// key's index puts it above the one-byte limit.
const graphTuplesFixtureSQL = `
create table graph_tuples (
  seq bigserial primary key,
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  at timestamptz not null,
  who jsonb not null,
  source_event bigint not null,
  legacy_source_seq bigint,
  asserted boolean not null default true
);
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  values ('supertag', 'seed', 'title', 'value', 'seed', now(), '{}', 0);
` + graphTuplesTriggersSQL + `
create table census_notes (id integer, flag integer);
create table census_keyed (id integer primary key, flag integer);
`

// graphTuplesTriggersSQL makes graph_tuples' three question triggers with the events and guards
// 20261203165025 gives them, each running guard_body, which raises, where the store's run
// graph_tuples_question_revisions: so a statement the census admits and the test then runs shows
// that no unreviewed trigger's body ran.
const graphTuplesTriggersSQL = `
create or replace trigger graph_tuples_question_revisions_inserted after insert on graph_tuples
  for each row when (new.kind = 'copied_from' and new.to_kind = 'ask') execute function guard_body();
create or replace trigger graph_tuples_question_revisions_changed after update on graph_tuples
  for each row when ((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask')) execute function guard_body();
create or replace trigger graph_tuples_question_revisions_deleted after delete on graph_tuples
  for each row when (old.kind = 'copied_from' and old.to_kind = 'ask') execute function guard_body();
`

// graphTuplesDatabase connects to a database of the test's own: installedGuardDatabase with
// graphTuplesFixtureSQL.
func graphTuplesDatabase(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	conn := installedGuardDatabase(t, ctx)
	if _, err := conn.Exec(ctx, graphTuplesFixtureSQL); err != nil {
		t.Fatalf("install graph_tuples and its question triggers: %v", err)
	}
	return conn
}

const (
	// graphTupleInsert begins an insert into graph_tuples that gives every column but seq, in the
	// order 20261203111020 names them.
	graphTupleInsert = "insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted) values "
	// safeTupleRow is a row of graphTupleInsert that no question trigger runs for: a
	// waits_on_person tuple to a value, as 20261203111020 appends.
	safeTupleRow = `('supertag', 'callout', 'waits_on_person', 'value', 'false', now(), '{"kind": "system", "id": "census-proof"}'::jsonb, 0, null, true)`
	// copiedFromAskRow is a row of graphTupleInsert that graph_tuples_question_revisions_inserted
	// runs for: a copied_from tuple from a block to an ask.
	copiedFromAskRow = `('block', 'b1', 'copied_from', 'ask', '5eed0000-0000-4000-8000-000000000001', now(), '{"kind": "system", "id": "census-proof"}'::jsonb, 1, null, true)`
	// safeTupleInsert is an insert into graph_tuples of safeTupleRow alone.
	safeTupleInsert = graphTupleInsert + safeTupleRow
	// firingTupleInsert is an insert into graph_tuples of copiedFromAskRow alone, which
	// graph_tuples_question_revisions_inserted runs for.
	firingTupleInsert = graphTupleInsert + copiedFromAskRow
	// tuplesUpdateByKey is an update of one graph_tuples row by its primary key that sets a column
	// no key holds or references: a bounded write by the bounded-write rule (boundedUpdate).
	tuplesUpdateByKey = "update graph_tuples set asserted = false where seq = 1"

	graphTuplesInserted = "graph_tuples_question_revisions_inserted"
	graphTuplesChanged  = "graph_tuples_question_revisions_changed"
	graphTuplesDeleted  = "graph_tuples_question_revisions_deleted"
)

// censusFunctionsSQL creates census_noop, a trigger function that returns NEW, and census_flag,
// a function that runs firingTupleInsert and returns 1, which a test gives a relation as its
// trigger, default, check or policy.
const censusFunctionsSQL = `create function census_noop() returns trigger language plpgsql as $$ begin return new; end $$;
create function census_flag() returns integer language plpgsql as $$ begin ` + firingTupleInsert + `; return 1; end $$;
`

// graphTuplesNonFiring are the question triggers that a census which admits an insert into
// graph_tuples shows cannot run, in name order, each with its reason.
var graphTuplesNonFiring = []nonFiringTrigger{
	{name: graphTuplesChanged, reason: nonFiringByEvent},
	{name: graphTuplesDeleted, reason: nonFiringByEvent},
	{name: graphTuplesInserted, reason: nonFiringByGuard},
}

// tuplesCensus takes the census of sqls, pending migrations in order, on conn, and answers the
// last one's census and its census of graph_tuples. It fails t unless the census read graph_tuples
// in the database and above the one-byte limit, so that a verdict on it proves something, and logs
// the refusals, so the run's -v output shows them.
func tuplesCensus(t *testing.T, ctx context.Context, conn *pgx.Conn, sqls ...string) (MigrationCensus, TableCensus) {
	t.Helper()
	pending := censusOf(t, ctx, conn, sqls)
	entry := pending[len(pending)-1]
	table, ok := tableNamed(entry, "graph_tuples")
	if !ok || !table.Exists || table.Bytes <= 1 {
		t.Fatalf("the census read graph_tuples as %+v (found %v); want it in the database and above the one-byte limit", table, ok)
	}
	t.Logf("%s: %q", entry.Migration.Name, entry.Refusals)
	return entry, table
}

// admitsTuples fails t unless the census of entry admitted graph_tuples for statements bounded
// writes, with no refusal at all, and showed that each of its three question triggers cannot run,
// by its reason (checkNonFiring).
func admitsTuples(t *testing.T, entry MigrationCensus, table TableCensus, statements int) {
	t.Helper()
	if entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 || table.BoundedWrites != statements {
		t.Fatalf("exemption %q, concurrent index %v, refusals %q, bounded writes %d; want no other exemption, no refusal and graph_tuples admitted for %d bounded writes",
			entry.TableSizeExemption, entry.ConcurrentIndex, entry.Refusals, table.BoundedWrites, statements)
	}
	checkNonFiring(t, entry, table, graphTuplesNonFiring...)
}

// refusesTuples fails t unless the census of entry refused graph_tuples on its size and the
// bounded-write rule, in one refusal that says each of says, and did not admit it.
func refusesTuples(t *testing.T, entry MigrationCensus, table TableCensus, says ...string) {
	t.Helper()
	if entry.TableSizeExemption != "" || table.BoundedWrites != 0 || !refusalSays(entry, append([]string{"graph_tuples is ", aboveTheLimit, boundedWritesRule}, says...)...) {
		t.Fatalf("exemption %q, bounded writes %d, refusals %q; want graph_tuples refused on its size, saying %q", entry.TableSizeExemption, table.BoundedWrites, entry.Refusals, says)
	}
}

// refusesTuplesAfter takes the census of a safe insert into graph_tuples, followed by sql where it
// is not "", as one migration after the earlier pending migration earlier, and fails t unless it
// refused graph_tuples saying each of says (refusesTuples).
func refusesTuplesAfter(t *testing.T, ctx context.Context, conn *pgx.Conn, earlier, sql string, says ...string) {
	t.Helper()
	migration := safeTupleInsert
	if sql != "" {
		migration += ";\n" + sql
	}
	entry, table := tuplesCensus(t, ctx, conn, earlier, migration)
	refusesTuples(t, entry, table, says...)
}

// An update of graph_tuples by its primary key, alone or beside a safe insert, is refused beside
// its question triggers, though it is a bounded write by the bounded-write rule: the proof that
// an unreviewed trigger cannot run covers an INSERT VALUES alone, and the refusal names the update's
// statement and graph_tuples_question_revisions_changed, which runs for an update by the rows it
// meets. A delete by key beside a safe insert is refused as no bounded write, naming the delete's
// statement and the enabled triggers, graph_tuples_question_revisions_deleted among them. A
// delete alone takes no bounded route and is refused on the size alone, as every delete-only
// migration is. None of them admits graph_tuples.
func TestCensusRefusesAnUpdateAndADeleteOfGraphTuplesBesideItsInstalledGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	const deleteByKey = "delete from graph_tuples where seq = 1"
	for _, row := range []struct {
		name, sql string
		says      []string
	}{
		{"an update by the primary key", tuplesUpdateByKey, []string{graphTuplesChanged, "statement 1 of the migration is an update"}},
		{"a safe insert beside an update by the primary key", safeTupleInsert + ";\n" + tuplesUpdateByKey, []string{graphTuplesChanged, "statement 2 of the migration is an update"}},
		{"a delete by the primary key beside a safe insert", safeTupleInsert + ";\n" + deleteByKey, []string{"and delete is not one", "statement 2 of the migration", graphTuplesDeleted}},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry, table := tuplesCensus(t, ctx, conn, row.sql)
			refusesTuples(t, entry, table, row.says...)
		})
	}
	t.Run("a delete by the primary key alone", func(t *testing.T) {
		entry, table := tuplesCensus(t, ctx, conn, deleteByKey)
		if table.BoundedWrites != 0 || !refusalSays(entry, "graph_tuples is ", aboveTheLimit) || refusalSays(entry, boundedWritesRule) || refusalSays(entry, "question_revisions") {
			t.Fatalf("want the general size-only refusal of a delete-only migration, naming no trigger: %+v", entry)
		}
	})
}

// The proof reads the value an insert gives graph_tuples' kind and to_kind, a text constant, a
// cast of one to text itself or SQL NULL, and the default of a column it leaves out, a constant
// default or none, which gives SQL NULL. So the census admits an insert whose kinds are cast to
// text and one that leaves kind to a constant default, and Postgres runs each with no body
// running. It admits too an insert that leaves kind out with no default, and ones that give kind
// or to_kind SQL NULL beside the other's firing value, since the guard is NULL for each row; kind
// and to_kind are NOT NULL, so Postgres refuses to run each (SQLSTATE 23502) and the test only
// classifies them. An insert that gives to_kind as DEFAULT is refused by the bounded-write rule,
// naming its row and column, and one that gives kind as 'copied_fromX'::varchar(11), which
// Postgres truncates to copied_from (the test checks that first), is refused naming the inserted
// trigger and kind, since the proof reads no cast but to text itself.
func TestCensusJudgesTheKindsOfATupleInsertByTheirConstantsAndDefaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	var truncated string
	if err := conn.QueryRow(ctx, "select 'copied_fromX'::varchar(11)").Scan(&truncated); err != nil || truncated != "copied_from" {
		t.Fatalf("'copied_fromX'::varchar(11) is %q (%v); want copied_from, so the row is one the inserted trigger runs for", truncated, err)
	}
	const who = `'{"kind": "system", "id": "census-proof"}'::jsonb`
	const withoutKind = "insert into graph_tuples (from_kind, from_id, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted) values "
	for _, row := range []struct {
		name, setup, restore, sql string
		// admit is whether the census admits the insert, and notNull whether Postgres then refuses
		// to run it for a NOT NULL column it leaves NULL, so the row only classifies it.
		admit, notNull bool
		says           []string
	}{
		{name: "kind and to_kind cast to text", sql: graphTupleInsert + "('supertag', 'callout', 'waits_on_person'::text, 'value'::text, 'false', now(), " + who + ", 0, null, true)", admit: true},
		{name: "kind left to a constant default", setup: "alter table graph_tuples alter kind set default 'waits_on_person'", restore: "alter table graph_tuples alter kind drop default",
			sql: withoutKind + "('supertag', 'callout', 'ask', 'false', now(), " + who + ", 0, null, true)", admit: true},
		{name: "kind left out with no default", sql: withoutKind + "('supertag', 'callout', 'ask', 'false', now(), " + who + ", 0, null, true)", admit: true, notNull: true},
		{name: "kind SQL null beside to_kind ask", sql: graphTupleInsert + "('supertag', 'callout', null, 'ask', 'false', now(), " + who + ", 0, null, true)", admit: true, notNull: true},
		{name: "to_kind SQL null beside kind copied_from", sql: graphTupleInsert + "('block', 'b1', 'copied_from', null, 'false', now(), " + who + ", 0, null, true)", admit: true, notNull: true},
		{name: "to_kind given as default", sql: graphTupleInsert + "('supertag', 'callout', 'waits_on_person', default, 'false', now(), " + who + ", 0, null, true)",
			says: []string{"and an insert whose values hold DEFAULT is not one (row 1, column to_kind)"}},
		{name: "kind given as a cast Postgres truncates to copied_from", sql: graphTupleInsert + "('block', 'b1', 'copied_fromX'::varchar(11), 'ask', '5eed0000-0000-4000-8000-000000000001', now(), " + who + ", 1, null, true)",
			says: []string{graphTuplesInserted, "statement 1 of the migration", "reads a nonconstant value of kind"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.setup != "" {
				if _, err := conn.Exec(ctx, row.setup); err != nil {
					t.Fatalf("%s: %v", row.setup, err)
				}
				t.Cleanup(func() {
					if _, err := conn.Exec(context.Background(), row.restore); err != nil {
						t.Errorf("%s: %v", row.restore, err)
					}
				})
			}
			entry, table := tuplesCensus(t, ctx, conn, row.sql)
			if !row.admit {
				refusesTuples(t, entry, table, row.says...)
				return
			}
			admitsTuples(t, entry, table, 1)
			if !row.notNull {
				runAdmitted(t, ctx, conn, row.sql)
				return
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var pgErr *pgconn.PgError
			if _, err := tx.Exec(ctx, row.sql); !errors.As(err, &pgErr) || pgErr.Code != "23502" {
				t.Fatalf("Postgres answered %v to the insert that leaves a NOT NULL kind empty; want its not-null refusal, SQLSTATE 23502, so the census only classifies it", err)
			}
		})
	}
}

// The census judges graph_tuples' triggers by their installed events and guards, so a change of
// them moves its verdict only where it moves what can run. Each step changes the catalog of the
// test's database, as an applied migration would, takes the census of the same safe insert, and
// restores the catalog when it ends: the inserted trigger replaced by one whose guard the safe row
// meets, refused naming the trigger and the row; the inserted trigger replaced by an equivalent
// guard that Postgres prints otherwise (the test checks that first), admitted and run; an
// unguarded BEFORE INSERT FOR EACH ROW trigger added and an AFTER INSERT FOR EACH STATEMENT
// trigger added, each refused naming it and why the census cannot show that it does not run.
// Last, kind takes a nondeterministic ICU collation, under which a kind that is no copied_from by
// its bytes can compare equal to copied_from: the three triggers are made again over it, and the
// census refuses naming the inserted trigger and the collation. This step leaves its change.
func TestCensusJudgesAChangedOrAddedTupleTriggerByItsInstalledGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	printed := func(t *testing.T) string {
		t.Helper()
		var definition string
		if err := conn.QueryRow(ctx, "select pg_get_triggerdef(oid) from pg_trigger where tgrelid = 'graph_tuples'::regclass and tgname = $1", graphTuplesInserted).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		return definition
	}
	installed := printed(t)
	const dropQuestionTriggers = "drop trigger graph_tuples_question_revisions_inserted on graph_tuples; drop trigger graph_tuples_question_revisions_changed on graph_tuples; drop trigger graph_tuples_question_revisions_deleted on graph_tuples;"
	for _, row := range []struct {
		name, setup, restore string
		// printedOtherwise says that the setup leaves the inserted trigger printed otherwise than
		// the fixture made it, which the step checks before its census.
		admit, printedOtherwise bool
		says                    []string
	}{
		{name: "the inserted trigger replaced by one the safe row meets",
			setup:   "create or replace trigger graph_tuples_question_revisions_inserted after insert on graph_tuples for each row when (new.kind = 'waits_on_person') execute function guard_body()",
			restore: graphTuplesTriggersSQL, printedOtherwise: true, says: []string{graphTuplesInserted, "is not proven non-firing for VALUES row 1"}},
		{name: "the inserted trigger replaced by an equivalent guard printed otherwise",
			setup:   "create or replace trigger graph_tuples_question_revisions_inserted after insert on graph_tuples for each row when (new.to_kind = 'ask' and new.kind = 'copied_from') execute function guard_body()",
			restore: graphTuplesTriggersSQL, printedOtherwise: true, admit: true},
		{name: "a before insert trigger for each row added", setup: "create trigger graph_tuples_before_insert before insert on graph_tuples for each row execute function guard_body()",
			restore: "drop trigger graph_tuples_before_insert on graph_tuples", says: []string{"graph_tuples_before_insert", "has no WHEN condition, so it runs for every row"}},
		{name: "an after insert trigger for each statement added", setup: "create trigger graph_tuples_after_insert_statement after insert on graph_tuples for each statement execute function guard_body()",
			restore: "drop trigger graph_tuples_after_insert_statement on graph_tuples", says: []string{"graph_tuples_after_insert_statement", "is a statement trigger that is not on the reviewed list"}},
		{name: "kind under a nondeterministic collation",
			setup: dropQuestionTriggers + " alter table graph_tuples alter column kind type text collate guard_collation;" + graphTuplesTriggersSQL,
			says:  []string{graphTuplesInserted, "kind, whose collation is not deterministic"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, row.setup); err != nil {
				t.Fatalf("%s: %v", row.setup, err)
			}
			if row.restore != "" {
				t.Cleanup(func() {
					if _, err := conn.Exec(context.Background(), row.restore); err != nil {
						t.Errorf("%s: %v", row.restore, err)
					}
				})
			}
			if now := printed(t); row.printedOtherwise && now == installed {
				t.Fatalf("the replaced trigger prints as the installed one did (%s); want another definition", now)
			}
			entry, table := tuplesCensus(t, ctx, conn, safeTupleInsert)
			if !row.admit {
				refusesTuples(t, entry, table, row.says...)
				return
			}
			admitsTuples(t, entry, table, 1)
			runAdmitted(t, ctx, conn, safeTupleInsert)
		})
	}
}

// A safe insert into graph_tuples beside a statement the proof does not read whole is refused
// beside its question triggers, and the refusal names the statement after the safe insert the
// proof read first: a $$ function that inserts a copied_from tuple to an ask, and a select that
// calls it; a procedure that inserts one; a view; a select; a select of graph_tuples; and a write
// of census_keyed, an ordinary table, that is no bounded write of it, whose refusal says why: an
// update whose WHERE calls census_probe, a function outside pg_catalog that the setup creates,
// compares the key by ===, an operator the setup creates over census_eq, another such function,
// or casts the key to census_dom, a domain whose check calls census_probe; an update by flag, a
// column outside the primary key; an update that sets flag to an expression; and an insert whose
// rows a query gives.
// A new table, a trigger function that inserts such a tuple, a trigger on the table and an insert
// into it are refused at the trigger, whose table the census's snapshot does not hold, and a drop
// of graph_tuples and a drop of its deleted trigger, each spelled public . graph_tuples, are
// refused as drops of the table. A call of a procedure, a DO block, a prepare of a firing insert
// and a reset of every setting are refused as every bounded write beside them is, and the refusal
// says what the migration does. None of them admits graph_tuples.
func TestCensusRefusesASafeTupleInsertBesideAStatementTheProofDoesNotReadWhole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	if _, err := conn.Exec(ctx, `create function census_probe(integer) returns boolean language sql immutable as $$ select true $$;
		create function census_eq(integer, integer) returns boolean language sql immutable as $$ select $1 = $2 $$;
		create operator === (leftarg = integer, rightarg = integer, function = census_eq);
		create domain census_dom as integer check (census_probe(value))`); err != nil {
		t.Fatal(err)
	}
	notReadWhole := func(kind string) []string {
		return []string{"statement 2 of the migration (" + kind + ") is " + wholeStatementsRule}
	}
	voided := func(does string) []string {
		return []string{"and the migration " + does + ", and the census cannot read what such a statement changes of the table before the writes run"}
	}
	keyedWrite := func(why string) []string {
		return []string{`statement 2 of the migration writes "census_keyed", and ` + why}
	}
	const notByKey = "an update whose WHERE clause is not its primary key (id) compared with = or IN to literals is not one"
	for _, row := range []struct {
		name, sql string
		says      []string
	}{
		{"a $$ function that inserts a firing tuple, and a select that calls it",
			"create function census_fires() returns void language plpgsql as $$ begin " + firingTupleInsert + "; end $$;\nselect census_fires();",
			notReadWhole("create function")},
		{"a procedure that inserts a firing tuple", "create procedure census_fires() language plpgsql as $$ begin " + firingTupleInsert + "; end $$;",
			notReadWhole("create procedure")},
		{"a new table, a trigger function that inserts a firing tuple, a trigger on the table and an insert into it",
			"create table census_new (id integer);\ncreate function census_fires() returns trigger language plpgsql as $$ begin " + firingTupleInsert + "; return new; end $$;\n" +
				"create trigger census_new_fires after insert on census_new for each row execute function census_fires();\ninsert into census_new (id) values (1);",
			[]string{"a statement whose write target is unread is not one", "statement 4 of the migration"}},
		{"a view", "create view census_view as select * from census_notes;", notReadWhole("create view")},
		{"a select", "select 1;", notReadWhole("select")},
		{"a select of graph_tuples", "select count(*) from graph_tuples;", notReadWhole("select")},
		{"a drop of public . graph_tuples", "drop table public . graph_tuples;", []string{"a drop is not one", "statement 2 of the migration"}},
		{"a drop of the deleted question trigger on public . graph_tuples", "drop trigger graph_tuples_question_revisions_deleted on public . graph_tuples;",
			[]string{"a drop is not one", "statement 2 of the migration"}},
		{"an update of an ordinary table whose where clause calls a function outside pg_catalog", "update census_keyed set flag = 1 where census_probe(id);",
			keyedWrite(notByKey)},
		{"an update of an ordinary table whose where clause compares its key by an operator outside pg_catalog", "update census_keyed set flag = 1 where id === 1;",
			keyedWrite(notByKey)},
		{"an update of an ordinary table whose where clause casts its key to a domain whose check calls a function outside pg_catalog",
			"update census_keyed set flag = 1 where id::census_dom = 1;", keyedWrite(notByKey)},
		{"an update of an ordinary table by a column outside its primary key", "update census_keyed set flag = 2 where flag = 1;",
			keyedWrite("an update by flag, which is not its primary key (id), is not one")},
		{"an update of an ordinary table that sets a column to an expression", "update census_keyed set flag = flag + 1 where id = 1;",
			keyedWrite("an update that sets a column to something other than a literal (a constant, a cast of one, a SQL value function or a call of no argument of a pg_catalog function) is not one")},
		{"an insert into an ordinary table whose rows a query gives", "insert into census_keyed (id, flag) select 1, 1;",
			keyedWrite("an insert whose rows come from a query, not from a VALUES list, is not one")},
		{"a call of a procedure", "call census_procedure();", voided("calls a procedure")},
		{"a DO block that inserts a firing tuple", "do $$ begin " + firingTupleInsert + "; end $$;", voided("runs a DO block")},
		{"a prepare of a firing insert", "prepare census_fires as " + firingTupleInsert + ";", voided("holds a statement that is off the list of statements that keep the catalog reads on")},
		{"a reset of every setting", "reset all;", []string{"and a statement of the migration can change what its names resolve to"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry, table := tuplesCensus(t, ctx, conn, safeTupleInsert+";\n"+row.sql)
			refusesTuples(t, entry, table, row.says...)
		})
	}
}

// A safe insert into graph_tuples is admitted beside the other statements the proof reads whole:
// a set local of lock_timeout and a reset of statement_timeout; and an insert of literal rows into
// census_keyed, an ordinary table the database already holds, and an update of it by its primary
// key that sets a literal. census_keyed is above the one-byte limit, and the census admits it for
// its two bounded writes, so the migration has no refusal at all. Each migration then runs on the
// database, in a transaction the test rolls back, with no unreviewed trigger's body running.
func TestCensusAdmitsASafeTupleInsertBesideTimeoutsAndLiteralWritesOfAnOrdinaryTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	for _, row := range []struct {
		name, sql   string
		keyedWrites int
	}{
		{"a set local of lock_timeout and a reset of statement_timeout", "set local lock_timeout = '5s';\n" + safeTupleInsert + ";\nreset statement_timeout;", 0},
		{"an insert into and an update of an ordinary table",
			safeTupleInsert + ";\ninsert into census_keyed (id, flag) values (1, 1), (2, -1);\nupdate census_keyed set flag = 3 where id = 1;", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry, table := tuplesCensus(t, ctx, conn, row.sql)
			admitsTuples(t, entry, table, 1)
			if row.keyedWrites > 0 {
				keyed, ok := tableNamed(entry, "census_keyed")
				if !ok || !keyed.Exists || keyed.Bytes <= 1 || keyed.BoundedWrites != row.keyedWrites {
					t.Fatalf("the census read census_keyed as %+v (found %v); want it above the one-byte limit and admitted for %d bounded writes", keyed, ok, row.keyedWrites)
				}
			}
			runAdmitted(t, ctx, conn, row.sql)
		})
	}
}

// A safe insert into graph_tuples after an earlier pending migration that writes or changes
// graph_tuples is refused beside its question triggers, and the refusal names what refuses it:
//   - a view over graph_tuples, then an insert of a copied_from tuple to an ask into the view, or
//     an update of it that makes a tuple one, which Postgres writes through to graph_tuples: the
//     view is no table of the census's snapshot, so the write's target is unread;
//   - kind and to_kind swapped by renames of public . graph_tuples, which the when clauses read by
//     number, a foreign key ON UPDATE CASCADE from graph_tuples in either spelling, by which an
//     update of the key it references updates graph_tuples, and an insert into graph_tuples in
//     either spelling of a copied_from tuple to an ask or of a value that is no literal: each is a
//     write or a change of graph_tuples that no earlier admission judged, so the refusal names the
//     earlier migration as a change of the table.
func TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingChangeOfGraphTuples(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	if _, err := conn.Exec(ctx, "create table census_keys (id text primary key, code integer unique)"); err != nil {
		t.Fatal(err)
	}
	qualified := func(sql string) string { return strings.Replace(sql, "graph_tuples", "public . graph_tuples", 1) }
	unreadWrite := []string{"statement 2 of the migration", "a statement whose write target is unread is not one"}
	changed := []string{"and the earlier pending migration 0002_row.up.sql touches graph_tuples with more than bounded writes"}
	const cascade = "alter table graph_tuples add constraint census_keys_cascade foreign key (to_id) references census_keys (id) on update cascade not valid"
	for _, row := range []struct {
		name, earlier, sql string
		says               []string
	}{
		{"a view over graph_tuples, then an insert of a firing tuple into it", "create view census_tuples as select * from graph_tuples",
			strings.Replace(firingTupleInsert, "graph_tuples", "census_tuples", 1), unreadWrite},
		{"a view over graph_tuples, then an update of it that makes a tuple fire", "create view census_tuples as select * from graph_tuples",
			"update census_tuples set kind = 'copied_from', to_kind = 'ask' where seq = 1", unreadWrite},
		{"kind and to_kind swapped by renames of public . graph_tuples",
			qualified("alter table graph_tuples rename column kind to census_kind") + ";\n" + qualified("alter table graph_tuples rename column to_kind to kind") + ";\n" +
				qualified("alter table graph_tuples rename column census_kind to to_kind"),
			"", changed},
		{"a foreign key on update cascade from public . graph_tuples, then an update of the key it references", qualified(cascade),
			"update census_keys set id = 'b' where id = 'a'", changed},
		{"a foreign key on update cascade from graph_tuples, then an update of the key it references", cascade,
			"update census_keys set id = 'b' where id = 'a'", changed},
		{"an insert of a firing tuple into public . graph_tuples", qualified(firingTupleInsert), "", changed},
		{"an insert of a value that is no literal into public . graph_tuples",
			qualified(graphTupleInsert) + `('supertag', 'callout', 'waits_on_person', 'value', 'false', now(), jsonb_build_object('kind', 'system'), 0, null, true)`, "", changed},
		{"an insert of a firing tuple into graph_tuples", firingTupleInsert, "", changed},
	} {
		t.Run(row.name, func(t *testing.T) {
			refusesTuplesAfter(t, ctx, conn, row.earlier, row.sql, row.says...)
		})
	}
}

// A safe insert into graph_tuples after an earlier pending migration that can route a write of
// graph_tuples around the proof, through code or a relation the migration writes, is refused
// beside its question triggers, and the refusal names the earlier migration and its statement:
//   - a function and a procedure that insert a copied_from tuple to an ask, a trigger of
//     census_notes, a trigger of census_notes enabled, and a view over census_notes, named as
//     code;
//   - a statement other than a write the proof reads whole that names census_notes, which the
//     migration then writes: a trigger, a default set on a column or given to an added one, a
//     check, and a foreign key of census_other that references it ON UPDATE CASCADE, the default
//     and the check calling census_flag, which the setup creates to insert a copied_from tuple to
//     an ask;
//   - an insert into census_keyed whose rows a query gives, which the migration then writes too,
//     refused as an insert of the migration's own is;
//   - and a check calling census_flag added to census_refs, which the migration does not name, and
//     whose foreign keys reference census_keys ON UPDATE CASCADE, then an update of census_keys
//     that sets its primary key or the unique column the other key references: the update would
//     run the check on census_refs, and the refusal names it, as no bounded update of census_keys.
//
// The earlier pending migrations that write or change graph_tuples itself are
// TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingChangeOfGraphTuples, and those that void
// every bounded-write admission after them are
// TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingStatementOffTheKeepOnList.
func TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingRouteAroundTheProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	if _, err := conn.Exec(ctx, `create table census_keys (id text primary key, code integer unique);
		create table census_refs (id integer primary key, key_id text references census_keys (id) on update cascade, key_code integer references census_keys (code) on update cascade);
		create table census_other (id integer, note_id integer);
		`+censusFunctionsSQL); err != nil {
		t.Fatal(err)
	}
	const at = "statement 1 of the earlier pending migration 0002_row.up.sql, which applies before 0003_row.up.sql,"
	code := func(does string) []string {
		return []string{at + " " + does + ", whose code a write of the migration can run while the census does not read it"}
	}
	notesNamed := func(why string) []string {
		return []string{at + ` names census_notes as "census_notes", and an earlier pending migration may name it only in an insert or an update the proof reads whole: ` + why}
	}
	keysWritten := func(why string) []string {
		return []string{`statement 2 of the migration writes "census_keys", and ` + why}
	}
	for _, row := range []struct {
		name, earlier, sql string
		says               []string
	}{
		{"a function that inserts a firing tuple", "create function census_fires() returns trigger language plpgsql as $$ begin " + firingTupleInsert + "; return new; end $$", "",
			code("creates or replaces a function")},
		{"a procedure that inserts a firing tuple", "create procedure census_fires() language plpgsql as $$ begin " + firingTupleInsert + "; end $$", "",
			code("creates or replaces a procedure")},
		{"a trigger of an ordinary table", "create trigger census_notes_noop after insert on census_notes for each row execute function census_noop()", "",
			code("creates or replaces a trigger")},
		{"a trigger of an ordinary table enabled", "alter table census_notes enable trigger all", "", code("enables or disables a trigger")},
		{"a trigger of an ordinary table, then an insert into it", "create trigger census_notes_noop after insert on census_notes for each row execute function census_noop()",
			"insert into census_notes (id, flag) values (1, 1)", notesNamed("create trigger is not one")},
		{"a default set on a column of an ordinary table, then an insert into it that leaves the column out", "alter table census_notes alter column flag set default census_flag()",
			"insert into census_notes (id) values (1)", notesNamed("alter table is not one")},
		{"a column with a default added to an ordinary table, then an insert into it", "alter table census_notes add column fired integer default census_flag()",
			"insert into census_notes (id, flag) values (1, 1)", notesNamed("alter table is not one")},
		{"a check added to an ordinary table, then an insert into it", "alter table census_notes add constraint census_notes_fires check (census_flag() = 1) not valid",
			"insert into census_notes (id, flag) values (1, 1)", notesNamed("alter table is not one")},
		{"a foreign key of another table that references an ordinary table on update cascade, then an update of its key",
			"alter table census_other add constraint census_other_notes foreign key (note_id) references census_notes (id) on update cascade not valid",
			"update census_notes set id = 2 where id = 1", notesNamed("alter table is not one")},
		{"an insert into an ordinary table whose rows a query gives, then an insert into it", "insert into census_keyed (id, flag) select 1, 1",
			"insert into census_keyed (id, flag) values (3, 3)",
			[]string{at + ` writes "census_keyed", and an insert whose rows come from a query, not from a VALUES list, is not one`}},
		{"a check added to a table whose foreign key cascades an update of another, then an update of that table's primary key",
			"alter table census_refs add constraint census_refs_fires check (census_flag() = 1) not valid",
			"update census_keys set id = 'b' where id = 'a'", keysWritten("an update that sets id, a column of its primary key (id), is not one")},
		{"a check added to a table whose foreign key cascades an update of another, then an update of the unique column it references",
			"alter table census_refs add constraint census_refs_fires check (census_flag() = 1) not valid",
			"update census_keys set code = 2 where id = 'a'", keysWritten("an update that sets code, which a foreign key references, is not one")},
		{"a view over an ordinary table", "create view census_view as select * from census_notes", "", code("creates or replaces a view")},
	} {
		t.Run(row.name, func(t *testing.T) {
			refusesTuplesAfter(t, ctx, conn, row.earlier, row.sql, row.says...)
		})
	}
}

// A safe insert into graph_tuples after an earlier pending migration that holds a statement whose
// effect the census cannot read is refused, as every bounded write after it is, and the refusal
// names the earlier migration and what it does: a rule that inserts a copied_from tuple to an ask,
// then an insert into its table; an event trigger; a policy of census_notes calling census_flag,
// which the setup creates to insert such a tuple, then an update of census_notes; and a check
// calling census_flag added to census_flags, the domain of a column of census_domained, then an
// insert into census_domained.
func TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingStatementOffTheKeepOnList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	if _, err := conn.Exec(ctx, censusFunctionsSQL+`create domain census_flags as integer;
		create table census_domained (id integer, flag census_flags)`); err != nil {
		t.Fatal(err)
	}
	voided := func(does string) []string {
		return []string{"and the earlier pending migration 0002_row.up.sql " + does + ", and the census cannot read what such a statement changes of the table before this migration runs"}
	}
	const offTheList = "holds a statement that is off the list of statements that keep the catalog reads on"
	for _, row := range []struct {
		name, earlier, sql string
		says               []string
	}{
		{"a rule that inserts a firing tuple, then an insert into its table", "create rule census_notes_fires as on insert to census_notes do also " + firingTupleInsert,
			"insert into census_notes (id, flag) values (1, 1)", voided(offTheList)},
		{"an event trigger", "create event trigger census_ddl on ddl_command_start execute function census_noop()", "", voided("creates or alters an event trigger")},
		{"a policy of an ordinary table, then an update of it", "create policy census_notes_fires on census_notes using (census_flag() = 1)",
			"update census_notes set flag = 2 where id = 1", voided(offTheList)},
		{"a check added to the domain of an ordinary table's column, then an insert into the table", "alter domain census_flags add constraint census_flags_fire check (value = census_flag())",
			"insert into census_domained (id, flag) values (1, 1)", voided(offTheList)},
	} {
		t.Run(row.name, func(t *testing.T) {
			refusesTuplesAfter(t, ctx, conn, row.earlier, row.sql, row.says...)
		})
	}
}

// A safe insert into graph_tuples after an earlier pending migration whose one statement is a
// safe insert into graph_tuples too is admitted: the proof reads such an insert of an earlier
// pending migration as it reads one of the migration's own, so the rule that an earlier pending
// migration name graph_tuples only in a write the proof reads whole refuses the routes around the
// proof (TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingRouteAroundTheProof), and not every
// earlier write of the table. Spelled public . graph_tuples, the earlier insert is no write the
// census's reader of touched tables judges for that migration, so the census admitted no bounded
// write of graph_tuples there, and it refuses the later insert naming the earlier migration as a
// change of the table.
func TestCensusAdmitsASafeTupleInsertAfterAnEarlierPendingSafeTupleInsert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	t.Run("into graph_tuples", func(t *testing.T) {
		entry, table := tuplesCensus(t, ctx, conn, safeTupleInsert, safeTupleInsert)
		admitsTuples(t, entry, table, 1)
	})
	t.Run("into public . graph_tuples", func(t *testing.T) {
		entry, table := tuplesCensus(t, ctx, conn, strings.Replace(safeTupleInsert, "graph_tuples", "public . graph_tuples", 1), safeTupleInsert)
		refusesTuples(t, entry, table, "and the earlier pending migration 0002_row.up.sql touches graph_tuples with more than bounded writes")
	})
}

// Two pending migrations of the type migrations' shape, each an update of one nodes row by its
// two-column key that sets a literal and a safe insert into graph_tuples, are both admitted beside
// graph_tuples' question triggers. The later migration names nodes too, and an earlier pending
// migration may name a relation that a statement of the migration names in a bounded insert into
// it or a bounded update of it by its primary key, so the rule that refuses the routes around the
// proof through such a relation
// (TestCensusRefusesASafeTupleInsertAfterAnEarlierPendingRouteAroundTheProof) refuses no release
// of type migrations. Both migrations then run on the database, in order, in a transaction the
// test rolls back.
func TestCensusAdmitsTwoPendingNodeUpdatesEachBesideASafeTupleInsert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := graphTuplesDatabase(t, ctx)
	first := "update nodes set state = 'held' where kind = 'issue' and id = 'n1';\n" + safeTupleInsert + ";"
	later := "update nodes set state = 'closed' where kind = 'issue' and id = 'n2';\n" + safeTupleInsert + ";"
	pending := censusOf(t, ctx, conn, []string{first, later})
	for _, entry := range pending {
		tuples, ok := tableNamed(entry, "graph_tuples")
		if !ok || !tuples.Exists || tuples.Bytes <= 1 {
			t.Fatalf("%s: the census read graph_tuples as %+v (found %v); want it above the one-byte limit", entry.Migration.Name, tuples, ok)
		}
		admitsTuples(t, entry, tuples, 1)
		nodes, ok := tableNamed(entry, "nodes")
		if !ok || !nodes.Exists || nodes.Bytes <= 1 || nodes.BoundedWrites != 1 {
			t.Fatalf("%s: the census read nodes as %+v (found %v); want it above the one-byte limit and admitted for 1 bounded write", entry.Migration.Name, nodes, ok)
		}
	}
	runAdmitted(t, ctx, conn, first+"\n"+later)
}
