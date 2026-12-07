package pgmigrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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
			if !strings.Contains(out.String(), "touches "+row.table+": ") || !strings.Contains(out.String(), ", above the 1 bytes limit, admitted for bounded writes: ") ||
				!strings.Contains(out.String(), "each an insert of at most 1,000 literal rows or an update of at most 1,000 rows by their primary key, so its rows were not counted; enabled triggers, which run for each row those writes write: ") {
				t.Errorf("report:\n%s", out.String())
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
			"tuples", "and an insert whose values hold something other than a literal"},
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

// boundedTriggersFixtureSQL is the database the census tests of enabled triggers off the reviewed
// list judge their rows against. No trigger of it is on reviewedTriggers, and each table holds
// rows, so it is above the one-byte limit the tests run the census under (censusOf). graph_tuples
// holds the store's columns and the three triggers 20261203165018_question_map_revisions creates
// on it, as that migration writes them, each running a function that returns null. kept has an
// update and a delete trigger with no WHEN clause; matched an insert trigger whose clause compares
// by IS NOT DISTINCT FROM; either and called an insert trigger whose clause the census does not
// read, an OR and a function call. The four tables after them each have an insert trigger whose
// clause, alone, a row of kind x rules out: stated's fires for each statement; guarded's,
// guarded_copied, sits beside guarded_rewrites, a BEFORE INSERT trigger whose own clause a row of
// kind x rules out too; folded's compares a column of folded_ci, a nondeterministic collation; and
// defaulted's compares a column whose default, copied_from, meets the clause.
const boundedTriggersFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create function noop() returns trigger language plpgsql as $$ begin return null; end $$;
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
create trigger graph_tuples_question_revisions_inserted after insert on graph_tuples
  for each row when (new.kind = 'copied_from' and new.to_kind = 'ask')
  execute function noop();
create trigger graph_tuples_question_revisions_changed after update on graph_tuples
  for each row when ((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask'))
  execute function noop();
create trigger graph_tuples_question_revisions_deleted after delete on graph_tuples
  for each row when (old.kind = 'copied_from' and old.to_kind = 'ask')
  execute function noop();
create table kept (id int primary key, kind text not null);
create trigger kept_changed after update on kept for each row execute function noop();
create trigger kept_removed after delete on kept for each row execute function noop();
create table matched (id int primary key, kind text not null);
create trigger matched_copied after insert on matched for each row when (new.kind is not distinct from 'copied_from') execute function noop();
create table either (id int primary key, kind text not null);
create trigger either_copied after insert on either for each row when (new.kind = 'copied_from' or new.kind = 'moved_from') execute function noop();
create table called (id int primary key, kind text not null);
create trigger called_copied after insert on called for each row when (lower(new.kind) = 'copied_from') execute function noop();
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  select 'issue', 'n' || g, 'part_of', 'issue', 'm' || g, now(), '{}', g from generate_series(1, 100) g;
insert into kept select g, 'x' from generate_series(1, 10) g;
insert into matched select g, 'x' from generate_series(1, 10) g;
insert into either select g, 'x' from generate_series(1, 10) g;
insert into called select g, 'x' from generate_series(1, 10) g;
create table stated (id int primary key, kind text not null);
create trigger stated_inserted after insert on stated for each statement execute function noop();
create table guarded (id int primary key, kind text not null);
create trigger guarded_copied after insert on guarded for each row when (new.kind = 'copied_from') execute function noop();
create trigger guarded_rewrites before insert on guarded for each row when (new.kind = 'moved_from') execute function noop();
create collation folded_ci (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
create table folded (id int primary key, kind text collate folded_ci not null);
create trigger folded_copied after insert on folded for each row when (new.kind = 'copied_from') execute function noop();
create table defaulted (id int primary key, kind text default 'copied_from');
create trigger defaulted_copied after insert on defaulted for each row when (new.kind = 'copied_from') execute function noop();
insert into stated select g, 'x' from generate_series(1, 10) g;
insert into guarded select g, 'x' from generate_series(1, 10) g;
insert into folded select g, 'x' from generate_series(1, 10) g;
insert into defaulted select g, 'x' from generate_series(1, 10) g;
`

// boundedTriggersDatabase connects to a database of the test's own, loaded with
// boundedTriggersFixtureSQL (fixtureDatabase).
func boundedTriggersDatabase(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	return fixtureDatabase(t, ctx, "pgmigrate_triggers", "bounded-write trigger tests", boundedTriggersFixtureSQL)
}

// graphTupleColumns are the columns of the fixture's graph_tuples an insert of the trigger tests
// gives, as a type migration's insert gives them, the rest taking their defaults.
const graphTupleColumns = "insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values "

// A table above the limit is admitted for bounded writes beside enabled triggers off the reviewed
// list where no statement of the migration that touches it can run one, as the census reads each
// trigger's events and WHEN clause: the question map's three graph_tuples triggers beside an insert
// of rows as a type migration writes them (20261207001559_graph_supertags_check_branches), none of
// which copies an ask (the last copies a document: its kind meets the insert trigger's clause and
// its to_kind does not); an update and a delete trigger beside an insert; and an insert trigger
// whose clause compares by IS NOT DISTINCT FROM beside a row it does not match. The census admits
// each table with no refusal, names no trigger as one that runs, and names exactly the triggers it
// ruled out, each with a reason that names the one event the trigger fires on or the WHEN clause
// that rules it out, and the report's admission of the table names each of them with its reason.
// Each migration then runs on the fixture, in a transaction the test rolls back, so no shape
// admitted here is one Postgres refuses.
func TestCensusAdmitsABoundedWriteBesideTriggersNoneOfItsRowsCanRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedTriggersDatabase(t, ctx)
	for _, row := range []struct {
		name, sql, table string
		// ruledOut is each trigger the census must rule out, in its order, and a word its reason
		// must hold: the one event the trigger fires on, which no statement of the migration is,
		// or WHEN, where its clause rules it out.
		ruledOut [][2]string
	}{
		{"the question map's graph_tuples triggers beside rows that copy no ask", graphTupleColumns +
			`('attribute', 'check/branches', 'state', 'value', 'live', now(), '{"kind": "system", "id": "census-test"}'::jsonb, 0),
			('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "census-test"}'::jsonb, 0),
			('ask', 'a1', 'copied_from', 'document', 'd1', now(), '{}', 0)`, "graph_tuples", [][2]string{
			{"graph_tuples_question_revisions_changed", "update"},
			{"graph_tuples_question_revisions_deleted", "delete"},
			{"graph_tuples_question_revisions_inserted", "WHEN"},
		}},
		{"an update and a delete trigger beside an insert", "insert into kept (id, kind) values (11, 'copied_from'), (12, 'x')", "kept", [][2]string{
			{"kept_changed", "update"},
			{"kept_removed", "delete"},
		}},
		{"an insert trigger that compares by is not distinct from beside a row it does not match", "insert into matched (id, kind) values (11, 'moved_from')", "matched", [][2]string{
			{"matched_copied", "WHEN"},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := censusOf(t, ctx, conn, []string{row.sql})[0]
			table, ok := tableNamed(entry, row.table)
			if !ok || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("the census read %s as %+v (found %v); want it in the database and above the one-byte limit", row.table, table, ok)
			}
			if entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 || table.BoundedWrites != 1 {
				t.Fatalf("exemption %q, concurrent index %v, refusals %q, bounded writes %d; want no other exemption, no refusal and %s admitted for 1 bounded write",
					entry.TableSizeExemption, entry.ConcurrentIndex, entry.Refusals, table.BoundedWrites, row.table)
			}
			if len(table.Triggers) != 0 {
				t.Errorf("triggers that run %q, want none: no trigger of %s is on the reviewed list", table.Triggers, row.table)
			}
			var out strings.Builder
			(&Report{VersionTable: "schema_migrations", SchemaVersion: 1, TableLimit: 1, LongTransaction: CensusLongTransaction, Pending: []MigrationCensus{entry}}).Write(&out)
			var admission string
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "touches "+row.table+": ") && strings.Contains(line, "admitted for bounded writes") {
					admission = line
				}
			}
			if admission == "" {
				t.Errorf("the report admits no bounded write of %s:\n%s", row.table, out.String())
			}
			t.Log(admission)
			if len(table.RuledOut) != len(row.ruledOut) {
				t.Fatalf("ruled out %q; want the %d triggers %q", table.RuledOut, len(row.ruledOut), row.ruledOut)
			}
			for i, want := range row.ruledOut {
				if !strings.HasPrefix(table.RuledOut[i], want[0]+" (") || !strings.Contains(table.RuledOut[i], want[1]) {
					t.Errorf("ruled out %q, want %s ruled out with a reason that names %s", table.RuledOut[i], want[0], want[1])
				}
				if !strings.Contains(admission, table.RuledOut[i]) {
					t.Errorf("the report's admission of %s does not name %q: %s", row.table, table.RuledOut[i], admission)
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

// A table above the limit stays refused for bounded writes beside an enabled trigger off the
// reviewed list that a statement of the migration can run, or whose WHEN clause the census does
// not read: a graph_tuples row that copies an ask (kind copied_from, to_kind ask), which meets the
// clause of the question map's insert trigger; an update of graph_tuples by its key, which the
// question map's update trigger fires on whatever its clause; and an insert beside a trigger whose
// clause holds an OR, and beside one whose clause calls a function, though the row meets neither.
// Each refusal says the size and the rule, as any refusal of a bounded write does, and the table
// is not admitted. The refusal names the trigger the census cannot rule out and none of the
// table's other triggers, which it rules out, and the reason that follows the trigger's name names
// the event the trigger fires on, its WHEN clause where that is what the census cannot rule out,
// and the number of the row that meets the clause.
func TestCensusRefusesABoundedWriteBesideATriggerItCannotRuleOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := boundedTriggersDatabase(t, ctx)
	for _, row := range []struct {
		name, sql, table string
		// runs is the trigger the refusal must name, others the table's other enabled triggers,
		// which it must not, and markers the words its reason must hold.
		runs    string
		others  []string
		markers []string
	}{
		{"a row that copies an ask beside the question map's insert trigger", graphTupleColumns +
			`('attribute', 'check/branches', 'state', 'value', 'live', now(), '{}', 0),
			('ask', 'a1', 'copied_from', 'ask', 'q1', now(), '{}', 0)`, "graph_tuples",
			"graph_tuples_question_revisions_inserted", []string{"graph_tuples_question_revisions_changed", "graph_tuples_question_revisions_deleted"}, []string{"insert", "WHEN", "row 2"}},
		{"an update by its key beside the question map's update trigger", "update graph_tuples set asserted = false where seq = 1", "graph_tuples",
			"graph_tuples_question_revisions_changed", []string{"graph_tuples_question_revisions_deleted", "graph_tuples_question_revisions_inserted"}, []string{"update"}},
		{"an insert beside a trigger whose clause holds an or", "insert into either (id, kind) values (11, 'x')", "either",
			"either_copied", nil, []string{"insert", "WHEN"}},
		{"an insert beside a trigger whose clause calls a function", "insert into called (id, kind) values (11, 'x')", "called",
			"called_copied", nil, []string{"insert", "WHEN"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireTriggerRefusal(t, ctx, conn, row.sql, row.table, row.runs, row.others, row.markers)
		})
	}
}

// A table above the limit stays refused for bounded writes beside an enabled trigger off the
// reviewed list wherever the census cannot be sure that no row of the migration runs it, though
// the trigger's clause, as the rows give it, would be false: an insert beside a statement-level
// insert trigger, which fires once for the statement whatever its rows; an insert beside a trigger
// whose clause it makes false, while another enabled row-level BEFORE INSERT trigger of the table
// could change the row first; the same beside a trigger in a catalog that holds an = of two texts
// outside pg_catalog, and in one that holds a type named text there, each in a database of the
// row's own, since the census reads both across the catalog; the same beside a trigger whose
// column has a nondeterministic collation, under which other bytes can compare equal; a row
// that gives the compared column NULL, a cast of a string ('x'::text) or no value, so that the
// column takes its default, none of which the census reads as a value that makes the comparison
// false; and an insert with no column list, whose rows give the compared column, by its place in
// the table, a string of other bytes, since the census finds a row's value only through the
// column list (meetsClause). Each refusal names the trigger, as those of
// TestCensusRefusesABoundedWriteBesideATriggerItCannotRuleOut do, and the reason that follows its
// name says what the census could not rule out, with the number of the row where a row is why.
func TestCensusRefusesABoundedWriteBesideATriggerItCannotBeSureOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	shared := boundedTriggersDatabase(t, ctx)
	for _, row := range []struct {
		name, sql, table string
		// catalog is what a database of the row's own holds beside boundedTriggersFixtureSQL, ""
		// for the test's shared one: the census reads it across the catalog, so in the shared
		// database it would refuse every other row's table too.
		catalog string
		// runs is the trigger the refusal must name, and markers the words its reason must hold.
		runs    string
		markers []string
	}{
		{"an insert beside a statement-level insert trigger", "insert into stated (id, kind) values (11, 'x')", "stated", "",
			"stated_inserted", []string{"insert", "FOR EACH STATEMENT"}},
		{"an insert beside a trigger its row rules out, and another BEFORE INSERT trigger of the table", "insert into guarded (id, kind) values (11, 'x')", "guarded", "",
			"guarded_copied", []string{"insert", "BEFORE INSERT trigger guarded_rewrites"}},
		{"an insert beside a trigger its row rules out, in a catalog with an = of two texts outside pg_catalog", "insert into defaulted (id, kind) values (11, 'x')", "defaulted",
			"create operator public.= (leftarg = text, rightarg = text, function = texteq);",
			"defaulted_copied", []string{"insert", "outside pg_catalog"}},
		{"an insert beside a trigger its row rules out, in a catalog with a type named text outside pg_catalog", "insert into defaulted (id, kind) values (11, 'x')", "defaulted",
			"create type public.text as enum ('copied_from');",
			"defaulted_copied", []string{"insert", "outside pg_catalog"}},
		{"an insert beside a trigger its row rules out, on a column of a nondeterministic collation", "insert into folded (id, kind) values (11, 'x')", "folded", "",
			"folded_copied", []string{"insert", "WHEN clause is not one the census reads"}},
		{"a row that gives the compared column null", "insert into defaulted (id, kind) values (11, 'x'), (12, null)", "defaulted", "",
			"defaulted_copied", []string{"insert", "row 2"}},
		{"a row that gives the compared column a cast of a string", "insert into defaulted (id, kind) values (11, 'x'), (12, 'x'::text)", "defaulted", "",
			"defaulted_copied", []string{"insert", "row 2"}},
		{"rows that leave the compared column to its default", "insert into defaulted (id) values (11), (12)", "defaulted", "",
			"defaulted_copied", []string{"insert", "row 1"}},
		{"an insert with no column list", "insert into defaulted values (11, 'x'), (12, 'y')", "defaulted", "",
			"defaulted_copied", []string{"insert", "row 1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := shared
			if row.catalog != "" {
				conn = fixtureDatabase(t, ctx, "pgmigrate_triggers", "bounded-write trigger tests", boundedTriggersFixtureSQL+row.catalog)
			}
			requireTriggerRefusal(t, ctx, conn, row.sql, row.table, row.runs, nil, row.markers)
		})
	}
}

// requireTriggerRefusal runs the census of sql, one pending migration, on conn, and fails unless
// it reads table above the one-byte limit and refuses it on its size and the bounded-write rule,
// admitting no bounded write of it, in a refusal that names runs, the trigger the census cannot
// rule out, and none of others, the table's triggers it rules out, with a reason after the name
// runs that holds each of markers.
func requireTriggerRefusal(t *testing.T, ctx context.Context, conn *pgx.Conn, sql, table, runs string, others, markers []string) {
	t.Helper()
	entry := censusOf(t, ctx, conn, []string{sql})[0]
	census, ok := tableNamed(entry, table)
	if !ok || !census.Exists || census.Bytes <= 1 {
		t.Fatalf("the census read %s as %+v (found %v); want it in the database and above the one-byte limit", table, census, ok)
	}
	var refusal string
	for _, candidate := range entry.Refusals {
		if strings.Contains(candidate, table+" is ") && strings.Contains(candidate, aboveTheLimit) && strings.Contains(candidate, boundedWritesRule) {
			refusal = candidate
		}
	}
	if entry.TableSizeExemption != "" || census.BoundedWrites != 0 || refusal == "" {
		t.Fatalf("exemption %q, bounded writes %d, refusals %q; want %s refused on its size and the bounded-write rule", entry.TableSizeExemption, census.BoundedWrites, entry.Refusals, table)
	}
	t.Logf("%s: %q", entry.Migration.Name, refusal)
	at := strings.LastIndex(refusal, runs)
	if at < 0 {
		t.Fatalf("the refusal does not name %s, which the migration can run", runs)
	}
	reason := refusal[at+len(runs):]
	for _, marker := range markers {
		if !strings.Contains(reason, marker) {
			t.Errorf("the reason that follows %s, %q, does not name %s", runs, reason, marker)
		}
	}
	for _, other := range others {
		if strings.Contains(refusal, other) {
			t.Errorf("the refusal names %s, which no statement of the migration can run", other)
		}
	}
}
