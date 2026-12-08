package pgmigrate

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// viewsFixtureSQL adds, to codeBaseFixtureSQL, refs, which references big with on delete cascade;
// v, a view of big; vv, a view of v; and sv, a view of small. Each view is automatically
// updatable, so a write to it writes its base table.
const viewsFixtureSQL = `
create table refs (id int primary key, big_id int references big (id) on delete cascade) with (autovacuum_enabled = off);
insert into refs select g, g from generate_series(1, 10) g;
create view v as select * from big;
create view vv as select * from v;
create view sv as select * from small;
`

// The census reads a write to a view as the same write of each base table the view resolves to,
// through views over views: an insert, an update and a delete through v, a view of big the catalog
// holds, through a view of big the migration makes and one an earlier pending migration makes, and
// through vv, a view of v, each read big as the base table the statement writes. The census reads
// the same tables as for the same write of big run directly, refs among them, which a foreign key
// with on delete cascade reaches from big for the update and the delete, prints big as touched
// through a view, with the statement, the write and the view, and refuses big for its size through
// the view. CensusTables reads big as a table the statement names, not as one only code reaches.
// Beside a bounded insert into big, an update through v still refuses big. An insert through sv, a
// view of small, which is within the limit, names small and refuses nothing. Each migration runs
// on a copy of the fixture, in a transaction rolled back.
func TestCensusReadsAWriteThroughAViewAsAWriteOfItsBaseTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, viewsFixtureSQL)
	views := []string{"v", "vv", "pv", "sv"}
	tablesOf := func(entry MigrationCensus) []string {
		var tables []string
		for _, table := range entry.Tables {
			if !slices.Contains(views, table.Name) {
				tables = append(tables, table.Name+" through "+table.Through)
			}
		}
		slices.Sort(tables)
		return tables
	}
	for _, kind := range []struct{ name, write, verb string }{
		{"an insert", "insert into %s (id, note) select 1000, 1", "inserts into"},
		{"an update", "update %s set note = 0", "updates"},
		{"a delete", "delete from %s where id = 1", "deletes from"},
	} {
		t.Run(kind.name, func(t *testing.T) {
			direct := []string{fmt.Sprintf(kind.write, "big") + ";"}
			directCensus := censusOf(t, ctx, conn, direct)[0]
			t.Run("direct", func(t *testing.T) {
				requireRuns(t, ctx, check, direct)
				if _, ok := tableNamed(directCensus, "big"); !ok || !slices.ContainsFunc(directCensus.Refusals, func(refusal string) bool {
					return strings.HasPrefix(refusal, "big is ") && strings.Contains(refusal, aboveTheLimit)
				}) {
					t.Errorf("the census of %q read %+v and refused %q; want big read and refused for its size", direct, directCensus.Tables, directCensus.Refusals)
				}
			})
			for _, source := range []struct {
				name, view string
				statement  int
				migrations func(write string) []string
			}{
				{"a view the catalog holds", "v", 1, func(write string) []string { return []string{write + ";"} }},
				{"a view the migration makes", "pv", 2, func(write string) []string { return []string{"create view pv as select * from big;\n" + write + ";"} }},
				{"a view an earlier pending migration makes", "pv", 1, func(write string) []string { return []string{"create view pv as select * from big;", write + ";"} }},
				{"a view of a view the catalog holds", "vv", 1, func(write string) []string { return []string{write + ";"} }},
			} {
				t.Run(source.name, func(t *testing.T) {
					migrations := source.migrations(fmt.Sprintf(kind.write, source.view))
					requireRuns(t, ctx, check, migrations)
					pending := censusOf(t, ctx, conn, migrations)
					entry := pending[len(pending)-1]
					if got, want := tablesOf(entry), tablesOf(directCensus); !slices.Equal(got, want) {
						t.Errorf("the census of %q reads %q; want %q, as the census of %q reads", migrations, got, want, direct)
					}
					if !refusedThrough(entry.Refusals, "big", "a view") {
						t.Errorf("the census of %q refused %q; want big refused for its size as a table it reaches through a view", migrations, entry.Refusals)
					}
					route := "(statement " + strconv.Itoa(source.statement) + " " + kind.verb + " " + source.view
					report := reportOf(pending)
					if !slices.ContainsFunc(strings.Split(report, "\n"), func(line string) bool {
						return touchesThrough(line, "big", "a view", []string{route})
					}) {
						t.Errorf("the census of %q prints no line touches big through a view %s…):\n%s", migrations, route, report)
					}
					if len(migrations) == 1 {
						tables, err := CensusTables(ctx, conn, migrations[0])
						if err != nil || !slices.ContainsFunc(tables, func(table TouchedTable) bool {
							return table.Name == "big" && table.Through == "" && !table.Conditional
						}) {
							t.Errorf("CensusTables(%q) = %+v, %v; want big, as a table the statement names", migrations[0], tables, err)
						}
					}
				})
			}
		})
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an update through a view beside a bounded insert into its base table", migrations: []string{
			"insert into big (id, note) values (1000, 1);\nupdate v set note = 0;"},
			reaches: []reached{{table: "big", route: []string{"(statement 2 updates v"}, view: true}}, runs: true},
		{name: "an insert through a view of a table within the limit", migrations: []string{"insert into sv (id, note) values (1, 1);"},
			reaches: []reached{{table: "small", route: []string{"(statement 1 inserts into sv"}, view: true}}, refusesNothing: true, runs: true},
		{name: "control: an insert through a view of a table within the limit is admitted", migrations: []string{"insert into sv (id, note) values (1, 1);"},
			refusesNothing: true, runs: true},
	}, nil)
}

// viewRoutesFixtureSQL adds tv, a view of no table whose instead of insert trigger runs
// tv_write(), which writes big; rv, a view of no table whose insert rule inserts into big instead;
// and qv, a view of no table whose instead of insert trigger runs qv_write(), which writes no
// table.
const viewRoutesFixtureSQL = `
create function tv_write() returns trigger language plpgsql as $$ begin ` + writesBig + `; return new; end $$;
create view tv as select 1 as id, 1 as note;
create trigger tv_ins instead of insert on tv for each row execute function tv_write();
create view rv as select 1 as id, 1 as note;
create rule rv_ins as on insert to rv do instead insert into big (id, note) values (1000, 1);
create function qv_write() returns trigger language plpgsql as $$ begin return new; end $$;
create view qv as select 1 as id, 1 as note;
create trigger qv_ins instead of insert on qv for each row execute function qv_write();
`

// The census reads the code a write to a view runs, as it reads the code a write to a table runs:
// an insert into a view whose instead of insert trigger's function writes big, a trigger the
// catalog holds and one the migration makes, reads big through code, naming the trigger and its
// function; an insert into a view whose insert rule inserts into big instead, a rule the catalog
// holds and one the migration makes, reads big through code; and so does an insert into a table
// the migration makes, whose insert rule also inserts into big. Each refuses big for its size. An
// instead of trigger whose function writes no table reaches nothing. Each migration runs on a copy
// of the fixture, in a transaction rolled back.
func TestCensusReadsTheRoutesOfAWriteToAView(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, viewRoutesFixtureSQL)
	big := func(route ...string) []reached {
		return []reached{{table: "big", route: append(route, ", which inserts into big")}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an instead of trigger the catalog holds", migrations: []string{"insert into tv (id, note) values (1, 1);"},
			reaches: big("(statement 1 inserts into tv, whose trigger tv_ins runs tv_write("), runs: true},
		{name: "an instead of trigger the migration makes", migrations: []string{"create view pv as select 1 as id, 1 as note;\n" +
			"create function pv_write() returns trigger language plpgsql as $$ begin " + writesBig + "; return new; end $$;\n" +
			"create trigger pv_ins instead of insert on pv for each row execute function pv_write();\ninsert into pv (id, note) values (1, 1);"},
			reaches: big("(statement 4 inserts into pv, whose trigger pv_ins runs pv_write("), runs: true},
		{name: "a rule of a view the catalog holds", migrations: []string{"insert into rv (id, note) values (1, 1);"}, reaches: big("(statement 1 "), runs: true},
		{name: "a rule of a view the migration makes", migrations: []string{"create view prv as select 1 as id, 1 as note;\n" +
			"create rule prv_ins as on insert to prv do instead insert into big (id, note) values (1000, 1);\ninsert into prv (id, note) values (1, 1);"},
			reaches: big("(statement 3 "), runs: true},
		{name: "a rule of a table the migration makes", migrations: []string{"create table small2 (id int);\n" +
			"create rule small2_ins as on insert to small2 do also insert into big (id, note) values (1000, 1);\ninsert into small2 (id) values (1);"},
			reaches: big("(statement 3 "), runs: true},
		{name: "control: an instead of trigger whose function writes no table", migrations: []string{"insert into qv (id, note) values (1, 1);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// unreadViewsFixtureSQL adds lr, whose insert rule also selects lo_unlink(0), a volatile built-in
// with no entry of its effect; lr2, whose insert rule also selects lr_dyn(), whose body EXECUTEs
// SQL built from a value it reads from a table; and lr3, whose insert rule also selects now().
const unreadViewsFixtureSQL = `
create table lr (id int) with (autovacuum_enabled = off);
create rule lr_ins as on insert to lr do also select lo_unlink(0);
create function lr_dyn() returns int language plpgsql as $$ declare n text; begin
  select relname into n from pg_class where relname = 'big'; execute format('delete from %I', n); return 1; end $$;
create table lr2 (id int) with (autovacuum_enabled = off);
create rule lr2_ins as on insert to lr2 do also select lr_dyn();
create table lr3 (id int) with (autovacuum_enabled = off);
create rule lr3_ins as on insert to lr3 do also select now();
`

// The census refuses a write to a view it cannot resolve to its base tables, and a rule whose
// actions it cannot read, naming the statement, the view or the rule, and the reason: an insert
// into a view that a DO block creates by an EXECUTE of SQL built from a value it reads from a
// table; an insert into a table whose rule's action calls a volatile built-in with no entry of its
// effect; and an insert into a table whose rule's action calls a function whose body EXECUTEs SQL
// built from a value it reads. A rule whose action calls only a stable built-in refuses nothing. A
// migration that Postgres runs runs on a copy of the fixture, in a transaction rolled back.
func TestCensusRefusesAViewOrARuleItCannotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, unreadViewsFixtureSQL)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a view an execute of a value read from a table creates", migrations: []string{
			"do $$ declare n text; begin select relname into n from pg_class where relname = 'big'; " +
				"execute format('create view dv as select * from %I', n); end $$;\ninsert into dv (id, note) select 1000, 1;"},
			refusal: codeRefusal(2), naming: "inserts into dv", runs: true},
		{name: "a rule whose action calls a volatile built-in with no entry", migrations: []string{"insert into lr (id) values (1);"},
			refusal: codeRefusal(1), reason: "lo_unlink is a native function whose effect the census does not know", naming: "lr_ins"},
		{name: "a rule whose action calls a function that executes SQL built from a value it reads", migrations: []string{"insert into lr2 (id) values (1);"},
			refusal: codeRefusal(1), reason: "its body runs dynamic SQL (EXECUTE) at line", naming: "lr2_ins", runs: true},
		{name: "control: a rule whose action calls a stable built-in", migrations: []string{"insert into lr3 (id) values (1);"},
			refusesNothing: true, runs: true},
	}, nil)
}
