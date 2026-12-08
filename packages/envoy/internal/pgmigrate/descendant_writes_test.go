package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// descendantRow is one census of the descendant-write tests: a routeRow, whose reaches are tables
// code reaches, with descendants, the tables the census must print touched through an ancestor,
// each with fragments of its route, targets, the tables it must print touched through the
// statement, as a merge's or a copy's target, or as a partition an attach locks, and notDescendants,
// tables it must not print touched through an ancestor. fires says whether Postgres, running the
// migrations on the second fixture in a transaction rolled back (runsMarked), writes big's marker
// row, the row writesBig inserts: the trigger the route to big names fires, or, for a control, no
// trigger does. copy is the data the last migration, a copy … from stdin, reads where Postgres
// runs it.
type descendantRow struct {
	routeRow
	descendants    []reached
	targets        []reached
	notDescendants []string
	fires          bool
	copy           string
}

// runDescendants runs each row as a subtest (checkDescendants), one after another, so no two
// censuses of the fixture overlap.
func runDescendants(t *testing.T, ctx context.Context, conn, check *pgx.Conn, rows []descendantRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			checkDescendants(t, ctx, conn, check, row)
		})
	}
}

// checkDescendants runs one census of row's migrations under the one-byte limit and holds it to
// row's checks, as checkRoutes does, with each descendant printed through an ancestor and each
// target through the statement and, above the limit, refused for its size as reached that way.
// Where row.runs, it first runs the migrations on check (runsMarked).
func checkDescendants(t *testing.T, ctx context.Context, conn, check *pgx.Conn, row descendantRow) {
	t.Helper()
	if row.runs {
		runsMarked(t, ctx, check, row)
	}
	pending := censusOf(t, ctx, conn, row.migrations)
	report := reportOf(pending)
	lines := strings.Split(report, "\n")
	var refusals []string
	for _, entry := range pending {
		refusals = append(refusals, entry.Refusals...)
	}
	reach := func(r reached, via string) {
		if !slices.ContainsFunc(lines, func(line string) bool { return touchesThrough(line, r.table, via, r.route) }) {
			t.Errorf("the census of %q prints no line touches %s through %s (…) naming %q:\n%s", row.migrations, r.table, via, r.route, report)
		}
		above := slices.ContainsFunc(pending, func(entry MigrationCensus) bool {
			return slices.ContainsFunc(entry.Tables, func(table TableCensus) bool {
				return table.Name == r.table && table.Through == "" && table.Exists && table.Bytes > 1
			})
		})
		if above && !refusedThrough(refusals, r.table, via) {
			t.Errorf("the census of %q refused %q; want %s refused for its size as a table it reaches through %s", row.migrations, refusals, r.table, via)
		}
	}
	for _, r := range row.reaches {
		reach(r, "code")
	}
	for _, r := range row.descendants {
		reach(r, "an ancestor")
	}
	for _, r := range row.targets {
		reach(r, "the statement")
	}
	for _, table := range row.notDescendants {
		if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "touches "+table+" through an ancestor") }) {
			t.Errorf("the census of %q reads %s through an ancestor, whose write does not reach it:\n%s", row.migrations, table, report)
		}
	}
	for _, table := range row.notRead {
		if slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, "touches "+table+":") || strings.Contains(line, "touches "+table+" through")
		}) {
			t.Errorf("the census of %q reads %s, which nothing it runs writes:\n%s", row.migrations, table, report)
		}
	}
	if row.refusesNothing && len(refusals) != 0 {
		t.Errorf("the census of %q refused %q; want no refusal", row.migrations, refusals)
	}
	if len(row.reaches) == 0 && len(row.descendants) == 0 && len(row.notRead) == 0 {
		t.Fatalf("row %q has no census check", row.name)
	}
}

// runsMarked runs row's migrations, in order, on conn in one transaction it rolls back, the last
// through COPY where row.copy holds its data, and fails the test where Postgres refuses one, or
// where big's marker row (writesBig's id 1000) is there afterwards and row.fires is false, or
// missing and row.fires is true: the trigger the census follows is one Postgres fires there.
func runsMarked(t *testing.T, ctx context.Context, conn *pgx.Conn, row descendantRow) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for i, sql := range row.migrations {
		if row.copy != "" && i == len(row.migrations)-1 {
			_, err = tx.Conn().PgConn().CopyFrom(ctx, strings.NewReader(row.copy), sql)
		} else {
			_, err = tx.Exec(ctx, sql)
		}
		if err != nil {
			t.Errorf("Postgres refuses migration %d of %q on the fixture: %v", i+1, row.migrations, err)
			return
		}
	}
	var marked bool
	if err := tx.QueryRow(ctx, "select exists (select from big where id = 1000)").Scan(&marked); err != nil {
		t.Fatalf("read big's marker row after %q: %v", row.migrations, err)
	}
	if marked != row.fires {
		t.Errorf("Postgres runs %q and writes big's marker row: %v; want %v", row.migrations, marked, row.fires)
	}
}

// descendantTriggerSQL adds dw_big(), a trigger function that writes big's marker row, and
// dw_moves(), a before trigger function that adds 100 to the row's id, which moves it to the next
// partition of each family below.
const descendantTriggerSQL = `
create function dw_big() returns trigger language plpgsql as $$ begin ` + writesBig + `; return null; end $$;
create function dw_moves() returns trigger language plpgsql as $$ begin new.id := new.id + 100; return new; end $$;
`

// descendantCodeFixtureSQL adds, beside descendantTriggerSQL, one family of tables for each kind
// of descendant write, so the first route to big in each census is the one its row names. Each
// partitioned family partitions by range of id, one partition for each hundred:
//
//   - dw_ins, whose partition dw_ins_a has an insert trigger, with dw_ins_v, a view of it;
//   - dw_nest, whose partition dw_nest_mid is partitioned again, with the partition dw_nest_leaf,
//     which has an insert trigger;
//   - dw_inh, an ordinary table whose inheritance child dw_inh_c holds row 1 and has a row trigger
//     for an insert, an update and a delete, and a truncate trigger, with dw_inh_v, a view of it,
//     and dw_inh_only, a view of it alone (only);
//   - dw_stmt, whose partition dw_stmt_a holds row 1 and whose partition dw_stmt_b has a statement
//     insert trigger;
//   - dw_mvd, dw_mvi and dw_mvk, whose first partition holds row 1: dw_mvd_a has a delete trigger,
//     dw_mvi_b an insert trigger, and dw_mvk_a a before update trigger that moves the row into
//     dw_mvk_b, which has an insert trigger;
//   - dw_trunc, whose partition dw_trunc_a has a truncate trigger;
//   - dw_merge, whose partition dw_merge_b has an insert trigger;
//   - dw_copy, whose partition dw_copy_a has an insert trigger.
const descendantCodeFixtureSQL = descendantTriggerSQL + `
create table dw_ins (id int, note int) partition by range (id);
create table dw_ins_a partition of dw_ins for values from (0) to (100);
create trigger dw_ins_a_big after insert on dw_ins_a for each row execute function dw_big();
create view dw_ins_v as select * from dw_ins;
create table dw_nest (id int, note int) partition by range (id);
create table dw_nest_mid partition of dw_nest for values from (0) to (100) partition by range (id);
create table dw_nest_leaf partition of dw_nest_mid for values from (0) to (100);
create trigger dw_nest_leaf_big after insert on dw_nest_leaf for each row execute function dw_big();
create table dw_inh (id int, note int);
create table dw_inh_c () inherits (dw_inh);
insert into dw_inh_c values (1, 0);
create trigger dw_inh_c_ins after insert on dw_inh_c for each row execute function dw_big();
create trigger dw_inh_c_upd after update on dw_inh_c for each row execute function dw_big();
create trigger dw_inh_c_del after delete on dw_inh_c for each row execute function dw_big();
create trigger dw_inh_c_trunc after truncate on dw_inh_c for each statement execute function dw_big();
create view dw_inh_v as select * from dw_inh;
create view dw_inh_only as select * from only dw_inh;
create table dw_stmt (id int, note int) partition by range (id);
create table dw_stmt_a partition of dw_stmt for values from (0) to (100);
create table dw_stmt_b partition of dw_stmt for values from (100) to (200);
insert into dw_stmt values (1, 0);
create trigger dw_stmt_b_big after insert on dw_stmt_b for each statement execute function dw_big();
create table dw_mvd (id int, note int) partition by range (id);
create table dw_mvd_a partition of dw_mvd for values from (0) to (100);
create table dw_mvd_b partition of dw_mvd for values from (100) to (200);
insert into dw_mvd values (1, 0);
create trigger dw_mvd_a_big after delete on dw_mvd_a for each row execute function dw_big();
create table dw_mvi (id int, note int) partition by range (id);
create table dw_mvi_a partition of dw_mvi for values from (0) to (100);
create table dw_mvi_b partition of dw_mvi for values from (100) to (200);
insert into dw_mvi values (1, 0);
create trigger dw_mvi_b_big after insert on dw_mvi_b for each row execute function dw_big();
create table dw_mvk (id int, note int) partition by range (id);
create table dw_mvk_a partition of dw_mvk for values from (0) to (100);
create table dw_mvk_b partition of dw_mvk for values from (100) to (200);
insert into dw_mvk values (1, 0);
create trigger dw_mvk_a_moves before update on dw_mvk_a for each row execute function dw_moves();
create trigger dw_mvk_b_big after insert on dw_mvk_b for each row execute function dw_big();
create table dw_trunc (id int, note int) partition by range (id);
create table dw_trunc_a partition of dw_trunc for values from (0) to (100);
create trigger dw_trunc_a_big after truncate on dw_trunc_a for each statement execute function dw_big();
create table dw_merge (id int, note int) partition by range (id);
create table dw_merge_a partition of dw_merge for values from (0) to (100);
create table dw_merge_b partition of dw_merge for values from (100) to (200);
create trigger dw_merge_b_big after insert on dw_merge_b for each row execute function dw_big();
create table dw_copy (id int, note int) partition by range (id);
create table dw_copy_a partition of dw_copy for values from (0) to (100);
create trigger dw_copy_a_big after insert on dw_copy_a for each row execute function dw_big();
`

// The census counts each descendant a write can reach as a table the statement writes, with the
// statement's write kind, and follows the code that descendant runs. An insert, a copy and a merge's
// insert action, under only too, reach each partition of a partitioned table, through nested
// partitions; an update, a delete and a truncate reach each inheritance child and partition unless
// the statement says only, also where a view or a called function issues the write. An update of
// a partitioned table can move a row between its partitions, which runs the delete triggers of the
// one it leaves and the insert triggers of the one it enters, whether its set list or a before
// update trigger changes the key. Postgres fires statement triggers only on the table a statement
// names, but a truncate's on each table it empties. A row trigger a descendant runs where an update
// moves a row into it does not stand for a later write that names that table in the same body, which
// runs its statement trigger. The controls are an insert and a copy into an ordinary parent, an
// update, a delete, a truncate and a merge under only, a view of the parent alone, a function's
// update under only, and a statement trigger of a partition a row reaches. Each migration runs on a
// copy of the fixture in a transaction rolled back, where big's marker row says whether a trigger
// the route names fires.
func TestCensusReadsTheCodeADescendantWriteRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, descendantCodeFixtureSQL)
	big := func(route ...string) []reached {
		return []reached{{table: "big", route: append(route, ", which inserts into big")}}
	}
	descendant := func(table string, route ...string) reached {
		return reached{table: table, route: route}
	}
	const moves = ", which can move a row between its partitions, deleting it from and inserting it into "
	runDescendants(t, ctx, conn, check, []descendantRow{
		{routeRow: routeRow{name: "an insert into a partitioned table runs its partition's insert trigger", migrations: []string{"insert into dw_ins (id) values (1);"},
			reaches: big("(statement 1 inserts into dw_ins, which inserts into its partition dw_ins_a, whose trigger dw_ins_a_big runs dw_big("), runs: true},
			descendants: []reached{descendant("dw_ins_a", "(statement 1 inserts into dw_ins, which inserts into its partition dw_ins_a)")}, fires: true},
		{routeRow: routeRow{name: "an insert reaches a partition of a partition", migrations: []string{"insert into dw_nest (id) values (1);"},
			reaches: big("(statement 1 inserts into dw_nest, which inserts into its partition dw_nest_mid, which inserts into its partition dw_nest_leaf, whose trigger dw_nest_leaf_big runs dw_big("), runs: true},
			descendants: []reached{descendant("dw_nest_mid", "(statement 1 inserts into dw_nest, which inserts into its partition dw_nest_mid)"),
				descendant("dw_nest_leaf", "(statement 1 inserts into dw_nest, which inserts into its partition dw_nest_mid, which inserts into its partition dw_nest_leaf)")}, fires: true},
		{routeRow: routeRow{name: "an update of an ordinary parent runs its child's update trigger", migrations: []string{"update dw_inh set note = 1 where id = 1;"},
			reaches: big("(statement 1 updates dw_inh, which updates its child table dw_inh_c, whose trigger dw_inh_c_upd runs dw_big("), runs: true},
			descendants: []reached{descendant("dw_inh_c", "(statement 1 updates dw_inh, which updates its child table dw_inh_c)")}, fires: true},
		{routeRow: routeRow{name: "a delete from an ordinary parent runs its child's delete trigger", migrations: []string{"delete from dw_inh where id = 1;"},
			reaches: big("(statement 1 deletes from dw_inh, which deletes from its child table dw_inh_c, whose trigger dw_inh_c_del runs dw_big("), runs: true},
			descendants: []reached{descendant("dw_inh_c", "(statement 1 deletes from dw_inh, which deletes from its child table dw_inh_c)")}, fires: true},
		{routeRow: routeRow{name: "control: an update of the parent only", migrations: []string{"update only dw_inh set note = 1 where id = 1;"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: a delete from the parent only", migrations: []string{"delete from only dw_inh where id = 1;"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: an insert into an ordinary parent", migrations: []string{"insert into dw_inh values (2, 0);"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "a truncate of a partitioned table runs its partition's truncate trigger", migrations: []string{"truncate dw_trunc;"},
			reaches: big("(statement 1 truncates dw_trunc, which truncates its partition dw_trunc_a, whose trigger dw_trunc_a_big runs dw_big("), runs: true},
			descendants: []reached{descendant("dw_trunc_a", "(statement 1 truncates dw_trunc, which truncates its partition dw_trunc_a)")}, fires: true},
		{routeRow: routeRow{name: "a truncate of an ordinary parent runs its child's truncate trigger", migrations: []string{"truncate dw_inh;"},
			reaches: big("(statement 1 truncates dw_inh, which truncates its child table dw_inh_c, whose trigger dw_inh_c_trunc runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: a truncate of the parent only", migrations: []string{"truncate only dw_inh;"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "a row moved out of a partition runs its delete trigger", migrations: []string{"update dw_mvd set id = 101 where id = 1;"},
			reaches: big("(statement 1 updates dw_mvd" + moves + "dw_mvd_a, whose trigger dw_mvd_a_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a row moved into a partition runs its insert trigger", migrations: []string{"update dw_mvi set id = 101 where id = 1;"},
			reaches: big("(statement 1 updates dw_mvi" + moves + "dw_mvi_b, whose trigger dw_mvi_b_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a before update trigger that changes the key moves the row", migrations: []string{"update dw_mvk set note = 1 where id = 1;"},
			reaches: big("(statement 1 updates dw_mvk" + moves + "dw_mvk_b, whose trigger dw_mvk_b_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: a row moved into a partition with only a statement insert trigger", migrations: []string{"update dw_stmt set id = 101 where id = 1;"},
			notRead: []string{"big"}, runs: true}},
		{routeRow: routeRow{name: "control: a row inserted into a partition with only a statement insert trigger", migrations: []string{"insert into dw_stmt values (150, 0);"},
			notRead: []string{"big"}, runs: true}},
		{routeRow: routeRow{name: "a merge into a partitioned table only still routes its insert", migrations: []string{
			"merge into only dw_merge m using (values (101)) s(id) on m.id = s.id when not matched then insert (id, note) values (s.id, 0);"},
			reaches: big("(statement 1 inserts into dw_merge, which inserts into its partition dw_merge_b, whose trigger dw_merge_b_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a merge's update of an ordinary parent runs its child's update trigger", migrations: []string{
			"merge into dw_inh t using (values (1)) s(id) on t.id = s.id when matched then update set note = 1;"},
			reaches: big("(statement 1 updates dw_inh, which updates its child table dw_inh_c, whose trigger dw_inh_c_upd runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: a merge's update of the parent only", migrations: []string{
			"merge into only dw_inh t using (values (1)) s(id) on t.id = s.id when matched then update set note = 1;"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true},
			targets: []reached{{table: "dw_inh", route: []string{"(statement 1 updates dw_inh)"}}}},
		{routeRow: routeRow{name: "a copy into a partitioned table runs its partition's insert trigger", migrations: []string{"copy dw_copy (id, note) from stdin;"},
			reaches: big("(statement 1 inserts into dw_copy, which inserts into its partition dw_copy_a, whose trigger dw_copy_a_big runs dw_big("), runs: true},
			descendants: []reached{descendant("dw_copy_a", "(statement 1 inserts into dw_copy, which inserts into its partition dw_copy_a)")}, fires: true, copy: "1\t0\n"},
		{routeRow: routeRow{name: "control: a copy into an ordinary parent", migrations: []string{"copy dw_inh (id, note) from stdin;"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true}, copy: "2\t0\n",
			targets: []reached{{table: "dw_inh", route: []string{"(statement 1 inserts into dw_inh)"}}}},
		{routeRow: routeRow{name: "an insert through a view of a partitioned table", migrations: []string{"insert into dw_ins_v (id) values (2);"},
			reaches: big("(statement 1 inserts into dw_ins_v, a view whose query reads dw_ins, which inserts into its partition dw_ins_a, whose trigger dw_ins_a_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "an update through a view of an ordinary parent", migrations: []string{"update dw_inh_v set note = 1 where id = 1;"},
			reaches: big("(statement 1 updates dw_inh_v, a view whose query reads dw_inh, which updates its child table dw_inh_c, whose trigger dw_inh_c_upd runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: an update through a view of the parent only", migrations: []string{"update dw_inh_only set note = 1 where id = 1;"},
			notRead: []string{"big", "dw_inh_c"}, runs: true}},
		{routeRow: routeRow{name: "an update a called function makes", migrations: []string{
			"create function dw_f() returns void language sql as $$ update dw_inh set note = 1 where id = 1 $$;\nselect dw_f();"},
			reaches: big("(statement 2 calls dw_f(), which updates dw_inh, which updates its child table dw_inh_c, whose trigger dw_inh_c_upd runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: an update of the parent only a called function makes", migrations: []string{
			"create function dw_f() returns void language sql as $$ update only dw_inh set note = 1 where id = 1 $$;\nselect dw_f();"},
			notRead: []string{"big", "dw_inh_c"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "a moved row's insert does not stand for a later insert that names the partition", migrations: []string{
			"create function dw_g() returns void language plpgsql as $$ begin update dw_stmt set id = 101 where id = 1; insert into dw_stmt_b values (150, 0); end $$;\nselect dw_g();"},
			reaches: big("(statement 2 calls dw_g(), which inserts into dw_stmt_b, whose trigger dw_stmt_b_big runs dw_big("), runs: true}, fires: true},
	})
}

// descendantSizeFixtureSQL adds dw_size, an empty partitioned table, whose partition dw_size_a
// holds a row; dw_deep, whose partition dw_deep_mid is partitioned again, with the partition
// dw_deep_leaf, which holds a row; and dw_kin, an empty ordinary table, whose inheritance child
// dw_kin_c holds a row. A partitioned table has no storage of its own, so each parent is 0 bytes,
// within the one-byte limit, and each table holding a row is above it.
const descendantSizeFixtureSQL = `
create table dw_size (id int, note int) partition by range (id);
create table dw_size_a partition of dw_size for values from (0) to (100) with (autovacuum_enabled = off);
insert into dw_size values (1, 0);
create table dw_deep (id int, note int) partition by range (id);
create table dw_deep_mid partition of dw_deep for values from (0) to (100) partition by range (id);
create table dw_deep_leaf partition of dw_deep_mid for values from (0) to (100) with (autovacuum_enabled = off);
insert into dw_deep values (1, 0);
create table dw_kin (id int, note int) with (autovacuum_enabled = off);
create table dw_kin_c () inherits (dw_kin) with (autovacuum_enabled = off);
insert into dw_kin_c values (1, 0);
`

// The census judges each descendant a write reaches on its own size, as a table a route reaches,
// which no exemption and no bounded write admits: an insert of one literal row into an empty
// partitioned table, the form a bounded write takes, is refused for its partition above the limit,
// and for a partition of a partition; an update, a delete and a truncate of it are refused so too,
// and so is an update of an ordinary parent for its child. Each refusal names the parent, the
// descendant and the write kind, and the census refuses nothing else, the empty parents among them.
// CensusTables reads each descendant as a table only a route reaches (Conditional), with that
// route, and not through a foreign key, and the runner's first lock still takes only the tables the
// statement names. The controls, an update of the parent only and an insert into an ordinary
// parent, read no child. Each migration runs on a copy of the fixture in a transaction rolled back.
func TestCensusJudgesADescendantWriteOnTheDescendantsSize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, descendantSizeFixtureSQL)
	for _, row := range []struct {
		name, sql string
		// refused holds each descendant the census refuses for its size, by its route.
		refused map[string]string
		// firstLocks are the tables the runner's first lock takes.
		firstLocks []string
		notRead    []string
	}{
		{name: "an insert of one row into a partitioned table", sql: "insert into dw_size (id, note) values (2, 0);",
			refused: map[string]string{"dw_size_a": "statement 1 inserts into dw_size, which inserts into its partition dw_size_a"}},
		{name: "an insert into a partitioned table reaches a partition of a partition", sql: "insert into dw_deep (id, note) values (2, 0);",
			refused: map[string]string{"dw_deep_leaf": "statement 1 inserts into dw_deep, which inserts into its partition dw_deep_mid, which inserts into its partition dw_deep_leaf"}},
		{name: "an update of a partitioned table", sql: "update dw_size set note = 1 where id = 1;",
			refused: map[string]string{"dw_size_a": "statement 1 updates dw_size, which updates its partition dw_size_a"}},
		{name: "a delete from a partitioned table", sql: "delete from dw_size where id = 1;",
			refused: map[string]string{"dw_size_a": "statement 1 deletes from dw_size, which deletes from its partition dw_size_a"}},
		{name: "a truncate of a partitioned table", sql: "truncate dw_size;", firstLocks: []string{"dw_size"},
			refused: map[string]string{"dw_size_a": "statement 1 truncates dw_size, which truncates its partition dw_size_a"}},
		{name: "an update of an ordinary parent", sql: "update dw_kin set note = 1 where id = 1;",
			refused: map[string]string{"dw_kin_c": "statement 1 updates dw_kin, which updates its child table dw_kin_c"}},
		{name: "control: an update of an ordinary parent only", sql: "update only dw_kin set note = 1 where id = 1;", notRead: []string{"dw_kin_c"}},
		{name: "control: an insert into an ordinary parent", sql: "insert into dw_kin (id, note) values (2, 0);", notRead: []string{"dw_kin_c"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireRuns(t, ctx, check, []string{row.sql})
			entry := censusOf(t, ctx, conn, []string{row.sql})[0]
			if len(entry.Refusals) != len(row.refused) {
				t.Errorf("the census of %q refused %q; want only the refusals of %v", row.sql, entry.Refusals, row.refused)
			}
			tables, err := CensusTables(ctx, conn, row.sql)
			if err != nil {
				t.Fatalf("CensusTables(%q): %v", row.sql, err)
			}
			for table, route := range row.refused {
				if !slices.ContainsFunc(entry.Refusals, func(refusal string) bool {
					return strings.HasPrefix(refusal, table+" is ") && strings.Contains(refusal, aboveTheLimit) &&
						strings.Contains(refusal, "; the migration reaches it through an ancestor ("+route+"), which no exemption")
				}) {
					t.Errorf("the census of %q refused %q; want %s refused for its size through an ancestor (%s)", row.sql, entry.Refusals, table, route)
				}
				if got, ok := tableNamed(entry, table); !ok || !got.Exists || got.Via != "an ancestor" || got.Route != route || got.BoundedWrites != 0 {
					t.Errorf("the census reads %s as %+v (found %v); want an existing table reached through an ancestor (%s), not admitted for bounded writes", table, got, ok, route)
				}
				if want := (TouchedTable{Name: table, Route: route, Via: "an ancestor", Conditional: true}); !slices.Contains(tables, want) {
					t.Errorf("CensusTables(%q) = %+v; want %+v", row.sql, tables, want)
				}
			}
			for _, table := range row.notRead {
				if slices.ContainsFunc(tables, func(got TouchedTable) bool { return got.Name == table }) {
					t.Errorf("CensusTables(%q) = %+v; want no %s", row.sql, tables, table)
				}
			}
			statements, err := statementsOfText(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			read, err := readParsedCode(ctx, conn, nil, row.sql, statements, nil, newCodeReader(ctx, conn, nil), unfiredTriggers{})
			if err != nil {
				t.Fatal(err)
			}
			if names, err := firstLockNames(ctx, conn, read, nil); err != nil || !slices.Equal(names, row.firstLocks) {
				t.Errorf("the runner's first lock of %q takes %v (%v); want %v, the tables the statement names", row.sql, names, err, row.firstLocks)
			}
		})
	}
}

// descendantLinksFixtureSQL adds, beside descendantTriggerSQL, the tables that pending migrations
// link, each family apart from the others:
//
//   - dw_lp, partitioned, with the empty partition dw_lp_a, for a partition a migration creates;
//   - dw_la, partitioned, with the empty partition dw_la_a, and dw_la_c, an ordinary table whose
//     insert trigger writes big, for a migration to attach;
//   - dw_ld, partitioned, with the empty partition dw_ld_a and the partition dw_ld_b, whose insert
//     trigger writes big, for a migration to detach or drop;
//   - dw_lh, an ordinary table, and dw_lk, which holds row 1 and whose update trigger writes big, for
//     a migration to make a child of dw_lh;
//   - dw_ln, an ordinary parent, whose child dw_ln_c holds row 1 and has an update trigger that
//     writes big;
//   - dw_pt, partitioned, whose partition dw_pt_a holds row 1, with no trigger: Postgres clones a row
//     trigger a migration makes on dw_pt onto each partition, and onto one created later;
//   - dw_pc, partitioned with no partition and a row insert trigger, which Postgres clones onto a
//     partition it attaches, and dw_pc_c, an ordinary table;
//   - dw_cy_a and dw_cy_b, two ordinary tables.
const descendantLinksFixtureSQL = descendantTriggerSQL + `
create table dw_lp (id int, note int) partition by range (id);
create table dw_lp_a partition of dw_lp for values from (0) to (100);
create table dw_la (id int, note int) partition by range (id);
create table dw_la_a partition of dw_la for values from (0) to (100);
create table dw_la_c (id int, note int);
create trigger dw_la_c_big after insert on dw_la_c for each row execute function dw_big();
create table dw_ld (id int, note int) partition by range (id);
create table dw_ld_a partition of dw_ld for values from (0) to (100);
create table dw_ld_b partition of dw_ld for values from (100) to (200);
create trigger dw_ld_b_big after insert on dw_ld_b for each row execute function dw_big();
create table dw_lh (id int, note int);
create table dw_lk (id int, note int);
insert into dw_lk values (1, 0);
create trigger dw_lk_big after update on dw_lk for each row execute function dw_big();
create table dw_ln (id int, note int);
create table dw_ln_c () inherits (dw_ln);
insert into dw_ln_c values (1, 0);
create trigger dw_ln_c_big after update on dw_ln_c for each row execute function dw_big();
create table dw_pt (id int, note int) partition by range (id);
create table dw_pt_a partition of dw_pt for values from (0) to (100);
insert into dw_pt values (1, 0);
create table dw_pc (id int, note int) partition by range (id);
create trigger dw_pc_big after insert on dw_pc for each row execute function dw_big();
create table dw_pc_c (id int, note int);
create table dw_cy_a (id int, note int);
create table dw_cy_b (id int, note int);
`

// The census reads the links between a parent and its descendants as each pending statement leaves
// them, in statement order, over the catalog's: a partition a migration creates, a table it attaches
// as a partition, a child table it creates, and a table it makes a child with inherit, each in the
// same migration or an earlier pending one, reach the code their writes run, as does a partition
// detached and attached again and one renamed after its attach, or under a renamed parent. A detach,
// a no inherit and a drop take the link away, and a table made again under a dropped partition's
// name is no partition. A row trigger of a partitioned table, the catalog's or one a migration makes
// before or after the partition, fires on a partition it creates or attaches, which Postgres clones
// it onto, where a statement writes that partition or an update moves a row into it; it fires no more
// on a table detached again. Links Postgres refuses as a cycle are read without looping.
// Registering link changes in the model reads no catalog; the census still resolves every additional
// lock target. Each migration Postgres accepts runs on a copy of the fixture in a transaction rolled
// back, where big's marker row says whether the trigger fires.
func TestCensusReadsPendingInheritanceLinksInStatementOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, descendantLinksFixtureSQL)
	big := func(route ...string) []reached {
		return []reached{{table: "big", route: append(route, ", which inserts into big")}}
	}
	const attach = "alter table dw_la attach partition dw_la_c for values from (100) to (200);"
	runDescendants(t, ctx, conn, check, []descendantRow{
		{routeRow: routeRow{name: "a partition the migration creates", migrations: []string{
			"create table dw_lp_new partition of dw_lp for values from (100) to (200);\n" +
				"create trigger dw_lp_new_big after insert on dw_lp_new for each row execute function dw_big();\ninsert into dw_lp (id) values (150);"},
			reaches: big("(statement 3 inserts into dw_lp, which inserts into its partition dw_lp_new, whose trigger dw_lp_new_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a partition an earlier pending migration creates", migrations: []string{
			"create table dw_lp_new partition of dw_lp for values from (100) to (200);\n" +
				"create trigger dw_lp_new_big after insert on dw_lp_new for each row execute function dw_big();", "insert into dw_lp (id) values (150);"},
			reaches: big("(statement 1 inserts into dw_lp, which inserts into its partition dw_lp_new, whose trigger dw_lp_new_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a table the migration attaches", migrations: []string{attach + "\ninsert into dw_la (id) values (150);"},
			reaches: big("(statement 2 inserts into dw_la, which inserts into its partition dw_la_c, whose trigger dw_la_c_big runs dw_big("), runs: true},
			descendants: []reached{{table: "dw_la_c", route: []string{"(statement 2 inserts into dw_la, which inserts into its partition dw_la_c)"}}}, fires: true},
		{routeRow: routeRow{name: "a table an earlier pending migration attaches", migrations: []string{attach, "insert into dw_la (id) values (150);"},
			reaches: big("(statement 1 inserts into dw_la, which inserts into its partition dw_la_c, whose trigger dw_la_c_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a partition renamed after its attach", migrations: []string{attach + "\nalter table dw_la_c rename to dw_la_moved;\ninsert into dw_la (id) values (150);"},
			reaches: big("(statement 3 inserts into dw_la, which inserts into its partition dw_la_moved, whose trigger dw_la_c_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a parent renamed after the attach", migrations: []string{attach + "\nalter table dw_la rename to dw_la_renamed;\ninsert into dw_la_renamed (id) values (150);"},
			reaches: big("(statement 3 inserts into dw_la_renamed, which inserts into its partition dw_la_c, whose trigger dw_la_c_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: a table attached and detached again", migrations: []string{attach + "\nalter table dw_la detach partition dw_la_c;\ninsert into dw_la (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
			targets: []reached{{table: "dw_la_c", route: []string{"(statement 1 attaches to dw_la the partition dw_la_c)"}}}, notDescendants: []string{"dw_la_c"}},
		{routeRow: routeRow{name: "a table the migration makes a child", migrations: []string{"alter table dw_lk inherit dw_lh;\nupdate dw_lh set note = 1 where id = 1;"},
			reaches: big("(statement 2 updates dw_lh, which updates its child table dw_lk, whose trigger dw_lk_big runs dw_big("), runs: true},
			descendants: []reached{{table: "dw_lk", route: []string{"(statement 2 updates dw_lh, which updates its child table dw_lk)"}}}, fires: true},
		{routeRow: routeRow{name: "a child table the migration creates", migrations: []string{
			"create table dw_lh_new () inherits (dw_lh);\ninsert into dw_lh_new values (5, 0);\n" +
				"create trigger dw_lh_new_big after delete on dw_lh_new for each row execute function dw_big();\ndelete from dw_lh where id = 5;"},
			reaches: big("(statement 4 deletes from dw_lh, which deletes from its child table dw_lh_new, whose trigger dw_lh_new_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: a child the migration takes away with no inherit", migrations: []string{"alter table dw_ln_c no inherit dw_ln;\nupdate dw_ln set note = 1 where id = 1;"},
			notRead: []string{"big"}, runs: true}},
		{routeRow: routeRow{name: "control: a table made a child and taken away again", migrations: []string{
			"alter table dw_lk inherit dw_lh;\nalter table dw_lk no inherit dw_lh;\nupdate dw_lh set note = 1 where id = 1;"},
			notRead: []string{"big"}, runs: true}},
		{routeRow: routeRow{name: "control: a partition the migration detaches", migrations: []string{"alter table dw_ld detach partition dw_ld_b;\ninsert into dw_ld (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
			targets: []reached{{table: "dw_ld_b", route: []string{"(statement 1 detaches from dw_ld the partition dw_ld_b)"}}}, notDescendants: []string{"dw_ld_b"}},
		{routeRow: routeRow{name: "a partition detached and attached again", migrations: []string{
			"alter table dw_ld detach partition dw_ld_b;\nalter table dw_ld attach partition dw_ld_b for values from (100) to (200);\ninsert into dw_ld (id) values (150);"},
			reaches: big("(statement 3 inserts into dw_ld, which inserts into its partition dw_ld_b, whose trigger dw_ld_b_big runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: a partition the migration drops", migrations: []string{"drop table dw_ld_b;\ninsert into dw_ld (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: a table made again under a dropped partition's name", migrations: []string{
			"delete from dw_ld where id = 1;\ndrop table dw_ld_b;\ncreate table dw_ld_b (id int, note int);\n" +
				"create trigger dw_ld_b_big after insert on dw_ld_b for each row execute function dw_big();\ninsert into dw_ld (id) values (1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "a row trigger the migration makes fires on a partition it then creates", migrations: []string{
			"create trigger dw_pt_big after insert on dw_pt for each row execute function dw_big();\n" +
				"create table dw_pt_new partition of dw_pt for values from (100) to (200);\ninsert into dw_pt_new values (150, 0);"},
			reaches: big("(statement 3 inserts into dw_pt_new, whose trigger dw_pt_big of its partitioned table dw_pt runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a row trigger the migration makes fires on a partition it created before", migrations: []string{
			"create table dw_pt_new partition of dw_pt for values from (100) to (200);\n" +
				"create trigger dw_pt_big after insert on dw_pt for each row execute function dw_big();\ninsert into dw_pt_new values (150, 0);"},
			reaches: big("(statement 3 inserts into dw_pt_new, whose trigger dw_pt_big of its partitioned table dw_pt runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "a row trigger the migration makes fires where an update moves a row into a partition it creates", migrations: []string{
			"create trigger dw_pt_big after insert on dw_pt for each row execute function dw_big();\n" +
				"create table dw_pt_new partition of dw_pt for values from (100) to (200);\nupdate dw_pt set id = 101 where id = 1;"},
			reaches: big("(statement 3 updates dw_pt, which can move a row between its partitions", "whose trigger dw_pt_big of its partitioned table dw_pt runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "the catalog's row trigger of a partitioned table fires on a table the migration attaches", migrations: []string{
			"alter table dw_pc attach partition dw_pc_c for values from (0) to (100);\ninsert into dw_pc_c values (1, 0);"},
			reaches: big("(statement 2 inserts into dw_pc_c, whose trigger dw_pc_big of its partitioned table dw_pc runs dw_big("), runs: true}, fires: true},
		{routeRow: routeRow{name: "control: the parent's row trigger on a table attached and detached again", migrations: []string{
			"alter table dw_pc attach partition dw_pc_c for values from (0) to (100);\nalter table dw_pc detach partition dw_pc_c;\ninsert into dw_pc_c values (1, 0);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		// Postgres refuses the second inherit as circular inheritance, so this migration does not run.
		{routeRow: routeRow{name: "links that make a cycle", migrations: []string{
			"alter table dw_cy_a inherit dw_cy_b;\nalter table dw_cy_b inherit dw_cy_a;\nupdate dw_cy_a set note = 1;"}},
			descendants: []reached{{table: "dw_cy_b", route: []string{"(statement 3 updates dw_cy_a, which updates its child table dw_cy_b)"}}}},
	})
	// Registering model links alone reads no catalog. A complete census can still need the
	// catalog to discover a default partition the operation locks.
	t.Run("registering model links reads no catalog", func(t *testing.T) {
		const sql = "alter table dw_x attach partition dw_y for values from (0) to (10);\nalter table dw_y no inherit dw_z;\n" +
			"alter table dw_y inherit dw_z;\nalter table dw_x detach partition dw_y;"
		code := newCodeReader(ctx, refusingCatalogQuerier{}, nil)
		statements, err := statementsOfText(sql)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			alter := statement.tree.GetAlterTableStmt()
			for _, command := range alter.GetCmds() {
				parent, child, linked, ok := linkOf(alter.GetRelation(), command.GetAlterTableCmd())
				if !ok {
					t.Fatal("the fixture contains a subcommand that changes no link")
				}
				change := code.unlink
				if linked {
					change = code.link
				}
				if err := code.onLink(parent, child, nil, change); err != nil {
					t.Fatalf("register model link: %v", err)
				}
			}
		}
		if len(code.relations) != 0 || len(code.relationNames) != 0 {
			t.Errorf("registering links loaded relations: %+v, %+v", code.relations, code.relationNames)
		}
	})
}
