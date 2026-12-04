package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/testwait"
)

// heldFixtureSQL is the database the census's held-relation tests judge their migrations against:
// asks, a table a list can hold, with an index and a pre-existing NOT VALID check constraint,
// asks_open, a view over it, f, a function outside pg_catalog, asks_existing_t, an enabled trigger
// of asks, asks_disabled_t, a disabled trigger of asks, asks_parent and asks_parent_trig, existing
// partitioned tables, asks_parent_off, one with a disabled insert row trigger, asks_part, a
// standalone table with a disabled trigger to attach, asks_inh_parent and asks_inh_child for
// inherit, asks_gp and its sub-partition asks_sub, and asks_base with referencing tables asks_ref,
// "order" and "AsksRef" for truncate … cascade and quoted names.
const heldFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table asks (id int primary key, kind text);
create index asks_kind on asks (kind);
create view asks_open as select id from asks;
create function f() returns int language sql as 'select 1';
alter table asks add constraint asks_existing_c check (id < f() + 10) not valid;
create function asks_existing_f() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger asks_existing_t before insert or update on asks for each row execute function asks_existing_f();
create trigger asks_disabled_t after delete on asks for each row execute function asks_existing_f();
alter table asks disable trigger asks_disabled_t;
create table asks_parent (id int) partition by range (id);
create table asks_parent_trig (id int) partition by range (id);
create trigger asks_parent_trig_t before insert on asks_parent_trig for each row execute function asks_existing_f();
create table asks_parent_off (id int) partition by range (id);
create trigger asks_parent_off_t before insert on asks_parent_off for each row execute function asks_existing_f();
alter table asks_parent_off disable trigger asks_parent_off_t;
create table asks_part (id int);
create trigger asks_part_disabled_t after delete on asks_part for each row execute function asks_existing_f();
alter table asks_part disable trigger asks_part_disabled_t;
create table asks_inh_parent (id int);
create table asks_inh_child (id int);
create table asks_gp (id int, sub int) partition by range (id);
create table asks_sub partition of asks_gp for values from (0) to (100) partition by range (sub);
create table asks_base (id int primary key);
create table asks_ref (id int primary key, base_id int references asks_base (id));
create table "order" (id int primary key, base_id int references asks_base (id));
create table "AsksRef" (id int primary key, base_id int references asks_base (id));
create function order_f() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger order_existing_t before insert on "order" for each row execute function order_f();
create trigger order_disabled_t after delete on "order" for each row execute function order_f();
alter table "order" disable trigger order_disabled_t;
`

// heldAsks is a list that holds asks, with a measurement a refusal must quote.
var heldAsks = HeldRelation{Name: "asks", Measurement: "measured in this test: a holder in every sample"}

// heldCensus runs one census of sqls, as pending migrations numbered from 2, after the version 1
// the fixture records, with held as the census's held relations, and answers the report.
func heldCensus(t *testing.T, ctx context.Context, conn *pgx.Conn, held HeldRelations, sqls ...string) *Report {
	t.Helper()
	migrations := make([]Migration, len(sqls))
	for i, sql := range sqls {
		version := i + 2
		migrations[i] = Migration{Version: version, Name: fmt.Sprintf("%04d_held.up.sql", version), SQL: sql}
	}
	report, err := Census(ctx, conn, migrations, "schema_migrations", CensusOptions{Held: held})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if len(report.Pending) != len(migrations) {
		t.Fatalf("the census read %d pending migrations, want %d", len(report.Pending), len(migrations))
	}
	return report
}

// A migration that adds a column to a table on the census's list of held relations takes ACCESS
// EXCLUSIVE on it, where the release that serves reads the table with so few gaps that every
// attempt of the runner's retry budget meets a holder with a chance of 1 % or more, so the census
// refuses it, naming the statement's kind, the table, the measurement that put the table on the
// list, a table of its own as the way, and the section that says how the table comes off the list.
// Control: the same census with no list admits the same migration.
func TestCensusRefusesAnAddedColumnOnAHeldTableAndAdmitsItWithNoList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_held", "held-relation tests", heldFixtureSQL)
	const addColumn = "alter table asks add column c integer"
	const section = `README.md, "Relations read without a gap"`
	report := heldCensus(t, ctx, conn, HeldRelations{Relations: []HeldRelation{heldAsks}, Section: section}, addColumn)
	var out strings.Builder
	report.Write(&out)
	t.Logf("with the list:\n%s", out.String())
	refusals := report.Pending[0].Refusals
	if len(refusals) != 1 || !report.Refused() {
		t.Fatalf("refusals %q, want one", refusals)
	}
	for _, want := range []string{
		"alter table … add column takes ACCESS EXCLUSIVE on asks, which the release that serves reads with so few gaps that every attempt of the runner's retry budget meets a holder with a chance of 1 % or more",
		"(" + heldAsks.Measurement + ")",
		"put the new column in a table of its own instead",
		"asks comes off the census's list of such relations only in the pull request that makes its reads short, with the measurement run again (" + section + ")",
	} {
		if !strings.Contains(refusals[0], want) {
			t.Errorf("the refusal lacks %q:\n%s", want, refusals[0])
		}
	}
	if !strings.Contains(out.String(), "census: REFUSED 0002_held.up.sql: alter table … add column takes ACCESS EXCLUSIVE on asks") {
		t.Errorf("the report does not name the migration with its refusal:\n%s", out.String())
	}

	noSection := heldCensus(t, ctx, conn, HeldRelations{Relations: []HeldRelation{heldAsks}}, addColumn)
	if len(noSection.Pending[0].Refusals) != 1 || !strings.HasSuffix(noSection.Pending[0].Refusals[0], "with the measurement run again") {
		t.Errorf("with no section the census refuses %q, want one refusal ending without a section reference", noSection.Pending[0].Refusals)
	}

	control := heldCensus(t, ctx, conn, HeldRelations{}, addColumn)
	if control.Refused() {
		t.Errorf("with no list the census refuses %q, want it admitted", control.Pending[0].Refusals)
	}
}

// The census refuses ACCESS EXCLUSIVE on a held relation in each form a statement takes it, with
// the way that fits it, and refuses a migration with statements it cannot read wherever the
// database holds any held relation (failing closed). It refuses nothing where the relation is not
// the one that exists in the database the census reads, where no held relation exists in the
// database, or where the migration is named in Exempt. Each row is one census of its migrations
// over the same fixture, with asks and asks_open held unless the row names another list, and its
// last migration's refusals must hold each of says, or be none where says is nil.
func TestCensusRefusesAccessExclusiveOnAHeldRelationAndNothingElse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_held", "held-relation tests", heldFixtureSQL)
	open := HeldRelation{Name: "asks_open", Measurement: "measured in this test: read by every search"}
	list := []HeldRelation{heldAsks, open, {Name: "fresh", Measurement: "a table no database holds"}}
	const section = `README.md, "Relations read without a gap"`
	unreadCommon := []string{
		"the database holds asks, asks_open",
		"the census cannot tell which of them the migration locks",
		"write the change as statements the census reads instead",
		"in place of a drop with cascade, drop each object that depends on it by its own name and then drop it without cascade",
		"(the measurements of each relation: " + section + ")",
	}
	unreadRefusal := func(what string) []string {
		return append([]string{"the census cannot read which relations " + what + " takes ACCESS EXCLUSIVE on"}, unreadCommon...)
	}
	changedTree := unreadRefusal("a write that can fire a trigger a pending migration creates, replaces or enables, while a pending migration changes an inheritance or partition tree whose new shape the census does not read,")
	for _, row := range []struct {
		name       string
		held       []HeldRelation
		exempt     []string
		migrations []string
		says       []string
	}{
		{name: "a changed view takes a view under a new name", migrations: []string{"create or replace view asks_open as select id from asks"},
			says: []string{"create or replace view takes ACCESS EXCLUSIVE on asks_open", "create the changed view under a new name instead", "asks_open comes off"}},
		{name: "a dropped index takes its table", migrations: []string{"drop index asks_kind"},
			says: []string{"drop index (through its index asks_kind) takes ACCESS EXCLUSIVE on asks", "write the change in a form that takes no ACCESS EXCLUSIVE on asks instead"}},
		{name: "two kinds on one table are one refusal", migrations: []string{"alter table asks add column c integer; alter table asks alter column kind set not null"},
			says: []string{"alter table … add column and alter table … alter column … set not null takes ACCESS EXCLUSIVE on asks", "write the change in a form that takes no ACCESS EXCLUSIVE on asks instead"}},
		{name: "a do block that locks the table cannot be read", migrations: []string{"do $$ begin update asks set kind = 'x'; end $$"},
			says: unreadRefusal("a do block")},
		{name: "a do block that clusters a held table is refused", migrations: []string{"do $$ begin cluster asks using asks_pkey; end $$"},
			says: unreadRefusal("a do block")},
		{name: "a do block that reindexes a held table is refused", migrations: []string{"do $$ begin reindex table asks; end $$"},
			says: unreadRefusal("a do block")},
		{name: "a do block that locks no held table is refused while a held relation exists", migrations: []string{"do $$ begin perform 1; end $$"},
			says: unreadRefusal("a do block")},
		{name: "a do block when no held relation exists in the database is admitted", held: []HeldRelation{{Name: "fresh", Measurement: "a table no database holds"}},
			migrations: []string{"do $$ begin perform 1; end $$"}},
		{name: "a drop function cascade whose function a trigger on asks uses is refused", migrations: []string{
			"create function asks_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_t after insert on asks for each row execute function asks_f()",
			"drop function asks_f() cascade",
		}, says: unreadRefusal("a drop with cascade, whose reach the census does not read,")},
		{name: "a call is refused", migrations: []string{"call do_work()"},
			says: unreadRefusal("a call")},
		{name: "an alter system is a kind the census does not know", migrations: []string{"alter system set work_mem = '64MB'"},
			says: unreadRefusal("a statement of a kind the census does not know (AlterSystemStmt)")},
		{name: "a security label is a kind the census does not know", migrations: []string{"security label on table asks is 'x'"},
			says: unreadRefusal("a statement of a kind the census does not know (SecLabelStmt)")},
		{name: "select of a function outside pg_catalog", migrations: []string{"select f()"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "select from a function outside pg_catalog in the from list", migrations: []string{"select * from f()"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "select of a function qualified with a schema outside pg_catalog", migrations: []string{"select public.f()"},
			says: unreadRefusal("a statement that calls the function public.f, whose body the census does not read,")},
		{name: "an insert whose values call a function outside pg_catalog", migrations: []string{"insert into asks (id, kind) values (1, f()::text)"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "an update whose set list calls a function outside pg_catalog", migrations: []string{"update asks set kind = f()::text where id = 1"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "a delete whose where calls a function outside pg_catalog", migrations: []string{"delete from asks where id = f()"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "a merge whose condition calls a function outside pg_catalog", migrations: []string{"merge into asks a using (select 1 as id) s on a.id = s.id and a.id = f() when matched then do nothing"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "a create table as with data that calls a function outside pg_catalog", migrations: []string{"create table side as select f() as n"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "a create table as with no data that calls a function outside pg_catalog is admitted", migrations: []string{"create table side as select f() as n with no data"}},
		{name: "an added column whose default calls a function outside pg_catalog", migrations: []string{"create table side (id int)", "alter table side add column c int default f()"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "an added column whose default calls only pg_catalog functions is admitted", migrations: []string{"create table side (id int)", "alter table side add column c timestamptz default now()"}},
		{name: "a changed default that calls a function outside pg_catalog runs nothing now, so only its lock is refused", migrations: []string{"alter table asks alter column id set default f()"},
			says: []string{"alter table … alter column … set default takes ACCESS EXCLUSIVE on asks"}},
		{name: "an index expression that calls a function outside pg_catalog", migrations: []string{"create index asks_f on asks (f())"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "an index expression that calls only pg_catalog functions is admitted", migrations: []string{"create index asks_lower on asks (lower(kind))"}},
		{name: "a check constraint checked now that calls a function outside pg_catalog", migrations: []string{"create table side (id int)", "alter table side add constraint side_c check (f() > 0)"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "a named not valid check constraint that calls a function outside pg_catalog is admitted until it is validated", migrations: []string{"create table side (id int)", "alter table side add constraint side_c check (f() > 0) not valid"}},
		{name: "an unnamed not valid check constraint that calls a function outside pg_catalog is refused where it is added", migrations: []string{"create table side (id int)", "alter table side add check (f() > 0) not valid"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "the validation of a check constraint that calls a function outside pg_catalog", migrations: []string{"create table side (id int)", "alter table side add constraint side_c check (f() > 0) not valid", "alter table side validate constraint side_c"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "the validation of a check constraint added under public-qualified name and validated unqualified", migrations: []string{"create table side (id int)", "alter table public.side add constraint side_c check (f() > 0) not valid", "alter table side validate constraint side_c"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "the validation of a check constraint the database holds that calls a function outside pg_catalog", migrations: []string{"alter table asks validate constraint asks_existing_c"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "an alter column type with a using expression that calls a function outside pg_catalog", migrations: []string{"create table side (id int)", "alter table side alter column id type bigint using f()"},
			says: unreadRefusal("a statement that calls the function f, whose body the census does not read,")},
		{name: "select lower is admitted", migrations: []string{"select lower('x')"}},
		{name: "select now is admitted", migrations: []string{"select now()"}},
		{name: "select of a pg_catalog function qualified with its schema is admitted", migrations: []string{"select pg_catalog.lower('x')"}},
		{name: "select of an aggregate of pg_catalog is admitted", migrations: []string{"select count(*) from asks"}},
		{name: "a create function, a create view and a create trigger run nothing now and are admitted", migrations: []string{
			"create function asks_g() returns trigger language plpgsql as $$ begin perform f(); return new; end $$; create view side_v as select f() as n; create trigger asks_g_t after delete on asks for each row execute function asks_g()",
		}},
		{name: "a call of a function that a pending migration creates under the name of one of pg_catalog", migrations: []string{
			"create function public.lower(integer) returns integer language sql as 'select 1'",
			"select lower('x')",
		}, says: unreadRefusal("a statement that calls the function lower, whose body the census does not read,")},
		{name: "an insert that fires a trigger this migration creates", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after insert on asks for each row execute function asks_n_f(); insert into asks (id) values (7)",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "an update that fires a trigger this migration creates", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after update on asks for each row execute function asks_n_f(); update asks set kind = 'x' where id = 7",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "an update that a trigger this migration creates for inserts alone does not fire", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after insert on asks for each row execute function asks_n_f(); update asks set kind = 'x' where id = 7",
		}},
		{name: "an insert that fires a trigger an earlier pending migration created", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after insert on asks for each row execute function asks_n_f()",
			"insert into asks (id) values (7)",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "an update that fires a trigger an earlier pending migration created", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after update on asks for each row execute function asks_n_f()",
			"update asks set kind = 'x' where id = 7",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "a write through a data-modifying with that fires a trigger an earlier pending migration created", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after insert on asks for each row execute function asks_n_f()",
			"with n as (insert into asks (id) values (7) returning id) select id from n",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "a truncate that fires a trigger an earlier pending migration created", migrations: []string{
			"create table side (id int); create function side_f() returns trigger language plpgsql as $$ begin return null; end $$; create trigger side_t after truncate on side for each statement execute function side_f()",
			"truncate side",
		}, says: unreadRefusal("a write that fires a trigger on side that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "a truncate cascade that fires a pending truncate trigger on a referencing table", migrations: []string{
			"create function ref_f() returns trigger language plpgsql as $$ begin return null; end $$; create trigger ref_t after truncate on asks_ref for each statement execute function ref_f()",
			"truncate asks_base cascade",
		}, says: unreadRefusal("a write that fires a trigger on asks_ref that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "an insert that fires a trigger whose function an earlier pending migration replaced", migrations: []string{
			"create or replace function asks_existing_f() returns trigger language plpgsql as $$ begin return new; end $$",
			"insert into asks (id) values (7)",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration creates or replaces, whose body the census does not read,")},
		{name: "a delete that fires a disabled trigger a pending migration enabled by name", migrations: []string{
			"alter table asks enable trigger asks_disabled_t",
			"delete from asks where id = 7",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration enables, whose body the census does not read,")},
		{name: "a delete that fires a disabled trigger a pending migration enabled with enable trigger all", migrations: []string{
			"alter table asks enable trigger all",
			"delete from asks where id = 7",
		}, says: unreadRefusal("a write that fires a trigger on asks that a pending migration enables, whose body the census does not read,")},
		{name: "an insert into an existing parent when a pending migration put a trigger on a new partition", migrations: []string{
			"create table asks_p1 partition of asks_parent for values from (0) to (100); create function part_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger part_t after insert on asks_p1 for each row execute function part_f()",
			"insert into asks_parent (id) values (1)",
		}, says: changedTree},
		{name: "an insert into a new partition when a pending migration put a row trigger on its existing parent", migrations: []string{
			"create table asks_p1 partition of asks_parent for values from (0) to (100); create function part_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger part_t after insert on asks_parent for each row execute function part_f()",
			"insert into asks_p1 (id) values (1)",
		}, says: changedTree},
		{name: "an insert into an existing parent when a pending migration attaches an existing partition with a pending trigger", migrations: []string{
			"alter table asks_parent attach partition asks_part for values from (0) to (100); create function part_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger part_t after insert on asks_part for each row execute function part_f()",
			"insert into asks_parent (id) values (1)",
		}, says: changedTree},
		{name: "an insert into an attached existing partition when a pending migration put a row trigger on its existing parent", migrations: []string{
			"alter table asks_parent attach partition asks_part for values from (0) to (100); create function part_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger part_t after insert on asks_parent for each row execute function part_f()",
			"insert into asks_part (id) values (1)",
		}, says: changedTree},
		{name: "an update on an existing parent when a pending migration inherits an existing child with a pending trigger", migrations: []string{
			"alter table asks_inh_child inherit asks_inh_parent; create function inh_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger inh_t after update on asks_inh_child for each row execute function inh_f()",
			"update asks_inh_parent set id = 1",
		}, says: changedTree},
		{name: "an update on an existing parent when a pending migration creates a child of it with a pending trigger", migrations: []string{
			"create table asks_inh_new (id int) inherits (asks_inh_parent); create function inh_new_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger inh_new_t after update on asks_inh_new for each row execute function inh_new_f()",
			"update asks_inh_parent set id = 1",
		}, says: changedTree},
		{name: "an insert into an existing grandparent when a pending migration put a trigger on a new sub-partition", migrations: []string{
			"create table asks_leaf partition of asks_sub for values from (0) to (100); create function leaf_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger leaf_t after insert on asks_leaf for each row execute function leaf_f()",
			"insert into asks_gp (id, sub) values (1, 1)",
		}, says: changedTree},
		{name: "an insert into an existing grandparent when a pending migration put a trigger on a new sub-partition under a changed session setting", migrations: []string{
			"set local work_mem = '64MB'; create table asks_leaf partition of asks_sub for values from (0) to (100); create function leaf_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger leaf_t after insert on asks_leaf for each row execute function leaf_f()",
			"insert into asks_gp (id, sub) values (1, 1)",
		}, says: changedTree},
		{name: "an insert into an unrelated table stays admitted when a pending migration attaches a partition with a pending trigger", migrations: []string{
			"alter table asks_parent attach partition asks_part for values from (0) to (100); create function part_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger part_t after insert on asks_part for each row execute function part_f()",
			"insert into asks (id) values (7)",
		}},
		{name: "a delete on an existing parent after attaching a partition and running enable trigger all", migrations: []string{
			"alter table asks_parent attach partition asks_part for values from (0) to (100); alter table asks_parent enable trigger all",
			"delete from asks_parent where id = 1",
		}, says: unreadRefusal("a write that fires a trigger on asks_parent that a pending migration enables, whose body the census does not read,")},
		{name: "a delete on an existing parent that already has an insert trigger after attaching a partition and running enable trigger all", migrations: []string{
			"alter table asks_parent_trig attach partition asks_part for values from (0) to (100); alter table asks_parent_trig enable trigger all",
			"delete from asks_parent_trig where id = 1",
		}, says: unreadRefusal("a write that fires a trigger on asks_parent_trig that a pending migration enables, whose body the census does not read,")},
		{name: "a delete on a new parent after attaching an existing partition and running enable trigger all", migrations: []string{
			"create table new_parent (id int) partition by range (id); alter table new_parent attach partition asks_part for values from (0) to (100); alter table new_parent enable trigger all",
			"delete from new_parent where id = 1",
		}, says: unreadRefusal("a write that fires a trigger on new_parent that a pending migration enables, whose body the census does not read,")},
		{name: "an insert into an existing table attached to a parent with a disabled insert row trigger after enable trigger all on the table alone", migrations: []string{
			"alter table asks_parent_off attach partition asks_part for values from (0) to (100); alter table only asks_part enable trigger all",
			"insert into asks_part (id) values (1)",
		}, says: unreadRefusal("a write that fires a trigger on asks_part that a pending migration enables, whose body the census does not read,")},
		{name: "an insert into a new partition of a parent with a disabled insert row trigger after enable trigger all on the partition alone", migrations: []string{
			"create table asks_np partition of asks_parent_off for values from (100) to (200); alter table only asks_np enable trigger all",
			"insert into asks_np (id) values (150)",
		}, says: unreadRefusal("a write that fires a trigger on asks_np that a pending migration enables, whose body the census does not read,")},
		{name: "a delete on an existing table attached to a new parent after enabling its own trigger by name", migrations: []string{
			"create table new_parent (id int) partition by range (id); alter table new_parent attach partition asks_part for values from (0) to (100); alter table asks_part enable trigger asks_part_disabled_t",
			"delete from asks_part where id = 1",
		}, says: unreadRefusal("a write that fires a trigger on asks_part that a pending migration enables, whose body the census does not read,")},
		{name: "a delete on an existing table attached to a new parent after enabling the parent's own trigger by name", migrations: []string{
			"create table new_parent (id int) partition by range (id); create trigger new_parent_t after delete on new_parent for each row execute function asks_existing_f(); alter table new_parent disable trigger new_parent_t; alter table new_parent attach partition asks_part for values from (0) to (100); alter table new_parent enable trigger new_parent_t",
			"delete from asks_part where id = 1",
		}, says: changedTree},
		{name: "a truncate cascade that fires a pending truncate trigger on a quoted reserved table name", migrations: []string{
			`create function order_trunc_f() returns trigger language plpgsql as $$ begin return null; end $$; create trigger order_trunc_t after truncate on "order" for each statement execute function order_trunc_f()`,
			"truncate asks_base cascade",
		}, says: unreadRefusal(`a write that fires a trigger on "order" that a pending migration creates or replaces, whose body the census does not read,`)},
		{name: "a truncate cascade that fires a pending truncate trigger on a quoted mixed-case table name", migrations: []string{
			`create function asks_ref_trunc_f() returns trigger language plpgsql as $$ begin return null; end $$; create trigger asks_ref_trunc_t after truncate on "AsksRef" for each statement execute function asks_ref_trunc_f()`,
			"truncate asks_base cascade",
		}, says: unreadRefusal(`a write that fires a trigger on "AsksRef" that a pending migration creates or replaces, whose body the census does not read,`)},
		{name: "a truncate cascade of a table whose name needs quotes", migrations: []string{`truncate "order" cascade`},
			says: unreadRefusal("a truncate … cascade of a table whose name needs quotes, whose foreign keys the census does not follow,")},
		{name: "a truncate cascade of a table whose name needs no quotes and that reaches no held relation is admitted", migrations: []string{"truncate asks_base cascade"}},
		{name: "a drop of a table whose name needs quotes", migrations: []string{`drop table "order"`},
			says: unreadRefusal("a drop of a table whose name needs quotes, whose foreign keys the census does not follow,")},
		{name: "a drop of a mixed-case table name that needs quotes", migrations: []string{`drop table "AsksRef"`},
			says: unreadRefusal("a drop of a table whose name needs quotes, whose foreign keys the census does not follow,")},
		{name: "a drop of a table whose name needs no quotes and whose key partner is not held is admitted", migrations: []string{"drop table asks_ref"}},
		{name: "an insert into a new parent after attaching a quoted table whose trigger function was replaced", migrations: []string{
			`create table new_order_parent (id int, base_id int) partition by range (id); alter table new_order_parent attach partition "order" for values from (0) to (100); create or replace function order_f() returns trigger language plpgsql as $$ begin return new; end $$`,
			"insert into new_order_parent (id) values (1)",
		}, says: changedTree},
		{name: "a delete on a new parent after attaching a quoted table and enabling its trigger", migrations: []string{
			`create table new_order_parent (id int, base_id int) partition by range (id); alter table new_order_parent attach partition "order" for values from (0) to (100); alter table "order" enable trigger order_disabled_t`,
			"delete from new_order_parent where id = 1",
		}, says: changedTree},
		{name: "an insert that fires a trigger of asks that already exists is admitted", migrations: []string{"insert into asks (id) values (7)"}},
		{name: "an update that fires a trigger of asks that already exists is admitted", migrations: []string{"update asks set kind = 'x' where id = 7"}},
		{name: "a write to a table no pending trigger is on is admitted", migrations: []string{
			"create function asks_n_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_n_t after insert on asks for each row execute function asks_n_f()",
			"create table side (id int); insert into side (id) values (1)",
		}},
		{name: "a migration that does not parse cannot be read", migrations: []string{"alter table asks add column c int generated always as (1) virtual"},
			says: unreadRefusal("the migration, which does not parse in the census's Postgres 17 grammar,")},
		{name: "reindex with concurrently false is refused", migrations: []string{"reindex (concurrently false) table asks"},
			says: []string{"reindex (through its indexes) takes ACCESS EXCLUSIVE on asks"}},
		{name: "reindex with concurrently 0 is refused", migrations: []string{"reindex (concurrently 0) table asks"},
			says: []string{"reindex (through its indexes) takes ACCESS EXCLUSIVE on asks"}},
		{name: "reindex with concurrently OFF is refused", migrations: []string{"reindex (concurrently 'OFF') table asks"},
			says: []string{"reindex (through its indexes) takes ACCESS EXCLUSIVE on asks"}},
		{name: "reindex with an unreadable concurrently option fails closed", migrations: []string{"reindex (concurrently 2) table asks"},
			says: []string{"reindex (through its indexes) takes ACCESS EXCLUSIVE on asks"}},
		{name: "reindex with concurrently 1 is admitted", migrations: []string{"reindex (concurrently 1) table asks"}},
		{name: "reindex with concurrently ON is admitted", migrations: []string{"reindex (concurrently 'ON') table asks"}},
		{name: "vacuum with full 1 is refused", migrations: []string{"vacuum (full 1) asks"},
			says: []string{"vacuum full takes ACCESS EXCLUSIVE on asks"}},
		{name: "vacuum with an unreadable full option fails closed", migrations: []string{"vacuum (full 'bogus') asks"},
			says: []string{"vacuum full takes ACCESS EXCLUSIVE on asks"}},
		{name: "vacuum with full 0 is admitted", migrations: []string{"vacuum (full 0) asks"}},
		{name: "a migration named in exempt is admitted", exempt: []string{"0002_held.up.sql"}, migrations: []string{"alter table asks add column c integer"}},
		{name: "a migration not named in exempt is held", exempt: []string{"0002_held.up.sql"}, migrations: []string{"select 1", "alter table asks add column c integer"},
			says: []string{"alter table … add column takes ACCESS EXCLUSIVE on asks"}},
		{name: "a migration with a version below an exempt one and a name not in exempt is held", exempt: []string{"0003_exempt.up.sql"}, migrations: []string{"alter table asks add column c integer"},
			says: []string{"alter table … add column takes ACCESS EXCLUSIVE on asks"}},
		{name: "a view an earlier pending migration creates", migrations: []string{"drop view asks_open; create view asks_open as select id from asks", "create or replace view asks_open as select id, kind from asks"}},
		{name: "a table the list holds that the database does not", migrations: []string{"create table fresh (id int)", "alter table fresh add column c integer"}},
		{name: "a table the database does not hold", migrations: []string{"alter table if exists fresh add column c integer"}},
		{name: "a lighter lock on a held table", migrations: []string{"alter table asks alter column kind set statistics 100; create index asks_id on asks (id); comment on table asks is 'x'"}},
		{name: "an idempotent drop of a trigger the table does not have", migrations: []string{"drop trigger if exists asks_t on asks"}},
		{name: "a drop if exists of a trigger an earlier pending migration creates", migrations: []string{
			"create function asks_f() returns trigger language plpgsql as $$ begin return new; end $$; create trigger asks_t after insert on asks for each row execute function asks_f()",
			"drop trigger if exists asks_t on asks",
		}, says: []string{"drop trigger takes ACCESS EXCLUSIVE on asks"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			relations := list
			if row.held != nil {
				relations = row.held
			}
			report := heldCensus(t, ctx, conn, HeldRelations{Relations: relations, Exempt: row.exempt, Section: section}, row.migrations...)
			refusals := report.Pending[len(report.Pending)-1].Refusals
			if row.says == nil {
				if len(refusals) > 0 {
					t.Fatalf("refusals %q, want none", refusals)
				}
				return
			}
			if len(refusals) != 1 {
				t.Fatalf("refusals %q, want one", refusals)
			}
			for _, want := range row.says {
				if !strings.Contains(refusals[0], want) {
					t.Errorf("the refusal lacks %q:\n%s", want, refusals[0])
				}
			}
		})
	}
}

// accessExclusiveFixtureSQL is the database TestTheCensusReadsAccessExclusiveAsPostgresTakesIt
// runs each form on: x, whose foreign key x_y references y and which w's key references, with an
// index, a trigger, a rule and a policy; a view and a materialized view over x; p, partitioned
// with a default partition, and c2, a table to attach to it; q, partitioned with none, whose
// partition Postgres detaches concurrently; and gone, a table with nothing on it.
const accessExclusiveFixtureSQL = `
create table y (id int primary key, n int);
create table x (id int primary key, y_id int constraint x_y references y (id), z int, body text);
create table w (id int primary key, x_id int references x (id));
create table gone (id int);
create index x_z on x (z);
create view v as select id from x;
create materialized view m as select id from x;
create unique index m_id on m (id);
create table p (id int, k int) partition by list (k);
create table p1 partition of p for values in (1);
create table pd partition of p default;
create table c2 (id int, k int);
create table q (id int, k int) partition by list (k);
create table q1 partition of q for values in (1);
create function f() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger x_t after insert on x for each row execute function f();
create rule x_r as on update to x do also notify x;
create policy x_p on x using (true);
`

// accessExclusiveForm is one statement TestTheCensusReadsAccessExclusiveAsPostgresTakesIt runs:
// its text, whether Postgres refuses it inside a transaction block, and the relations it takes
// ACCESS EXCLUSIVE on, sorted, as the test expects Postgres to take them.
type accessExclusiveForm struct {
	sql     string
	outside bool
	want    []string
}

// accessExclusiveForms are the forms the census reads ACCESS EXCLUSIVE locks of
// (exclusiveReader), and the lighter forms beside them.
var accessExclusiveForms = []accessExclusiveForm{
	// alter table: a subcommand that takes ACCESS EXCLUSIVE, and the lighter ones.
	{sql: "alter table x add column c integer", want: []string{"x"}},
	{sql: "alter table x add constraint x_c check (z > 0) not valid", want: []string{"x"}},
	{sql: "alter table x add constraint x_u unique (z)", want: []string{"x"}},
	{sql: "alter table x alter column z set default 1", want: []string{"x"}},
	{sql: "alter table x owner to current_user", want: []string{"x"}},
	{sql: "alter table x replica identity full", want: []string{"x"}},
	{sql: "alter table x enable row level security", want: []string{"x"}},
	{sql: "alter table x set (user_catalog_table = true)", want: []string{"x"}},
	{sql: "alter table x validate constraint x_y"},
	{sql: "alter table x add constraint x_q foreign key (z) references y (id)"},
	{sql: "alter table x alter column z set statistics 100"},
	{sql: "alter table x alter column z set (n_distinct = 10)"},
	{sql: "alter table x alter column z reset (n_distinct)"},
	{sql: "alter table x cluster on x_z"},
	{sql: "alter table x set without cluster"},
	{sql: "alter table x disable trigger x_t"},
	{sql: "alter table x enable trigger x_t"},
	{sql: "alter table x set (fillfactor = 70, autovacuum_enabled = off, toast.autovacuum_enabled = off)"},
	{sql: "alter table x reset (fillfactor)"},
	{sql: "alter table x validate constraint x_y, alter column z set statistics 10, add column c integer", want: []string{"x"}},
	// A foreign key's other table, when the key is dropped or rebuilt.
	{sql: "alter table x drop constraint x_y", want: []string{"x", "y"}},
	{sql: "alter table x drop column y_id", want: []string{"x", "y"}},
	{sql: "alter table x alter column y_id type bigint", want: []string{"x", "y"}},
	{sql: "alter table y alter column id type bigint", want: []string{"x", "y"}},
	// Partitions.
	{sql: "alter table p attach partition c2 for values in (2)", want: []string{"c2", "pd"}},
	{sql: "alter table p detach partition p1", want: []string{"p", "p1", "pd"}},
	{sql: "create table p3 partition of p for values in (3)", want: []string{"p", "pd"}},
	// An index's lock is its table's.
	{sql: "alter index x_z set tablespace pg_default", want: []string{"x"}},
	{sql: "alter index x_z set (fillfactor = 50)"},
	{sql: "alter materialized view m set (fillfactor = 50)"},
	{sql: "alter view v set (security_barrier = true)", want: []string{"v"}},
	// Views.
	{sql: "create or replace view v as select id from x", want: []string{"v"}},
	{sql: "create view v2 as select id from x"},
	// Renames.
	{sql: "alter table x rename to x2", want: []string{"x"}},
	{sql: "alter table x rename column z to z2", want: []string{"x"}},
	{sql: "alter table x rename constraint x_y to x_y2", want: []string{"x"}},
	{sql: "alter trigger x_t on x rename to x_t2", want: []string{"x"}},
	{sql: "alter view v rename to v2", want: []string{"v"}},
	{sql: "alter index x_z rename to x_z2"},
	{sql: "alter table x set schema public", want: []string{"x"}},
	// Drops.
	{sql: "drop table gone", want: []string{"gone"}},
	{sql: "drop table w", want: []string{"w", "x"}},
	{sql: "drop view v", want: []string{"v"}},
	{sql: "drop index x_z", want: []string{"x"}},
	{sql: "drop trigger x_t on x", want: []string{"x"}},
	{sql: "drop rule x_r on x", want: []string{"x"}},
	{sql: "drop policy x_p on x", want: []string{"x"}},
	{sql: "drop trigger if exists x_t on x", want: []string{"x"}},
	{sql: "drop trigger if exists nope on x"},
	{sql: "drop rule if exists nope on x"},
	{sql: "drop policy if exists nope on x"},
	// Truncate and lock table.
	{sql: "truncate w", want: []string{"w"}},
	{sql: "truncate x cascade", want: []string{"w", "x"}},
	{sql: "lock table x", want: []string{"x"}},
	{sql: "lock table x in access exclusive mode", want: []string{"x"}},
	{sql: "lock table v", want: []string{"v", "x"}},
	{sql: "lock table x in share mode"},
	{sql: "lock table x in exclusive mode"},
	// Rules and policies.
	{sql: "create rule x_r2 as on delete to x do also notify x", want: []string{"x"}},
	{sql: "create policy x_p2 on x using (true)", want: []string{"x"}},
	{sql: "alter policy x_p on x using (false)", want: []string{"x"}},
	// Rewrites and rebuilds.
	{sql: "reindex table x", want: []string{"x"}},
	{sql: "reindex (concurrently false) table x", want: []string{"x"}},
	{sql: "reindex index x_z", want: []string{"x"}},
	{sql: "cluster x using x_pkey", want: []string{"x"}},
	{sql: "refresh materialized view m", want: []string{"m"}},
	{sql: "refresh materialized view concurrently m"},
	// Triggers, indexes and functions.
	{sql: "create trigger x_t2 after insert on x for each row execute function f()"},
	{sql: "create or replace trigger x_t after insert on x for each row execute function f()"},
	{sql: "create index on x (z)"},
	{sql: "create or replace function f() returns trigger language plpgsql as $$ begin return null; end $$"},
	// Reads, writes and comments.
	{sql: "comment on table x is 'c'"},
	{sql: "select * from x for update"},
	{sql: "insert into x (id) values (100)"},
	// Forms Postgres refuses inside a transaction block. Each changes the database, so they run in
	// this order, after every other form: the concurrent build makes the index the concurrent drop
	// drops.
	{sql: "create index concurrently x_cic on x (z)", outside: true},
	{sql: "drop index concurrently x_cic", outside: true},
	{sql: "reindex index concurrently x_z", outside: true},
	{sql: "reindex (concurrently true) index x_z", outside: true},
	{sql: "alter table q detach partition q1 concurrently", outside: true, want: []string{"q1"}},
	{sql: "vacuum full x", outside: true, want: []string{"x"}},
	{sql: "vacuum (full true) x", outside: true, want: []string{"x"}},
	{sql: "vacuum (full false) x", outside: true},
	{sql: "vacuum x", outside: true},
}

// exclusiveRelation is one relation of the database before a form runs: its name, and the oid of
// the relation a lock on it holds up the reads of, itself or, for an index or a TOAST table, its
// table, with that relation's kind.
type exclusiveRelation struct {
	name  string
	owner uint32
	kind  string
}

// relationsBefore reads every relation of the database outside pg_catalog and
// information_schema, before a form runs, with its owner (exclusiveRelation).
func relationsBefore(t *testing.T, ctx context.Context, q Querier) map[uint32]exclusiveRelation {
	t.Helper()
	rows, err := q.Query(ctx, `select c.oid, c.oid::regclass::text, c.relkind::text, coalesce(x.indrelid, 0),
			coalesce((select o.oid from pg_class o where o.reltoastrelid = c.oid), 0)
		from pg_class c left join pg_index x on x.indexrelid = c.oid
		where c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace)`)
	if err != nil {
		t.Fatalf("read the relations: %v", err)
	}
	type row struct {
		oid, index, toast uint32
		name, kind        string
	}
	read, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var got row
		return got, r.Scan(&got.oid, &got.name, &got.kind, &got.index, &got.toast)
	})
	if err != nil {
		t.Fatalf("read the relations: %v", err)
	}
	byOID := map[uint32]row{}
	for _, r := range read {
		byOID[r.oid] = r
	}
	relations := map[uint32]exclusiveRelation{}
	for _, r := range read {
		owner := r
		for owner.index != 0 || owner.toast != 0 {
			next := owner.index
			if next == 0 {
				next = owner.toast
			}
			owner = byOID[next]
		}
		relations[r.oid] = exclusiveRelation{name: r.name, owner: owner.oid, kind: owner.kind}
	}
	return relations
}

// heldOwners names, sorted, the relations a read waits at for a lock on each of oids: each oid's
// owner among relations, where it is a table, a partitioned table, a view, a materialized view or a
// foreign table, as exclusiveReader reads them. An oid relations does not hold is a relation the
// form created.
func heldOwners(relations map[uint32]exclusiveRelation, oids []uint32) []string {
	names := map[string]bool{}
	for _, oid := range oids {
		relation, ok := relations[oid]
		if !ok || !strings.Contains("rpvmf", relation.kind) {
			continue
		}
		names[relations[relation.owner].name] = true
	}
	return slices.Sorted(maps.Keys(names))
}

// readExclusive answers, sorted, the relations exclusiveReader reads form's statement to take
// ACCESS EXCLUSIVE on, reading the catalog in a transaction of conn, and fails the test where the
// census cannot read every lock of it.
func readExclusive(t *testing.T, ctx context.Context, tx pgx.Tx, sql string) []string {
	t.Helper()
	statements, ok := parseStatements(sql)
	if !ok {
		t.Fatalf("the census's parser does not read %q", sql)
	}
	keys, err := foreignKeys(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	reader := &exclusiveReader{ctx: ctx, tx: tx, indexes: map[string]rangeVar{}}
	reading, err := reader.read(statements, keys)
	if err != nil {
		t.Fatalf("read the locks of %q: %v", sql, err)
	}
	if len(reading.unread) > 0 {
		t.Fatalf("the census cannot read every lock of %q: %q", sql, reading.unread)
	}
	names := map[string]bool{}
	for _, lock := range reading.locks {
		names[lock.relation] = true
	}
	return slices.Sorted(maps.Keys(names))
}

// The census's reading of the relations a statement takes ACCESS EXCLUSIVE on (exclusiveReader)
// is the reading Postgres itself takes. Each form runs on a database of the test's own
// (accessExclusiveFixtureSQL), and the relations Postgres took ACCESS EXCLUSIVE on, of those that
// existed before the form ran, an index's and a TOAST table's read as their table's, must be the
// census's reading, read in the same database just before, and the relations the row expects. A
// form Postgres runs in a transaction block runs in one, which reads pg_locks for its own granted
// locks before it rolls back. A form Postgres refuses there runs alone, on a session of its own,
// while another session holds ACCESS SHARE on every table, view and materialized view and, as the
// planner locks them, their indexes: the form's first request for ACCESS EXCLUSIVE on one of them
// waits, ungranted in pg_locks, and the test cancels it there. Where the form instead waits for a
// transaction to end, as a concurrent build or drop waits for the holder's, another session takes
// the holder's place before the holder ends, so a later request is caught too. Each form of the
// second kind takes ACCESS EXCLUSIVE on one relation at most.
func TestTheCensusReadsAccessExclusiveAsPostgresTakesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_exclusive", "test of its ACCESS EXCLUSIVE reading", accessExclusiveFixtureSQL)
	var outside []accessExclusiveForm
	for _, form := range accessExclusiveForms {
		if form.outside {
			outside = append(outside, form)
			continue
		}
		t.Run(form.sql, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			relations := relationsBefore(t, ctx, tx)
			read := readExclusive(t, ctx, tx, form.sql)
			if _, err := tx.Exec(ctx, form.sql); err != nil {
				t.Fatalf("run the form: %v", err)
			}
			rows, err := tx.Query(ctx, `select relation from pg_locks
				where pid = pg_backend_pid() and locktype = 'relation' and mode = 'AccessExclusiveLock' and granted
					and database = (select oid from pg_database where datname = current_database())`)
			if err != nil {
				t.Fatal(err)
			}
			oids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
			if err != nil {
				t.Fatal(err)
			}
			compareExclusive(t, form, read, heldOwners(relations, oids))
		})
	}
	// The forms of the second kind change the database, so they run in turn, in their order, after
	// the first kind's, which each roll back.
	for _, form := range outside {
		t.Run(form.sql, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			relations := relationsBefore(t, ctx, tx)
			read := readExclusive(t, ctx, tx, form.sql)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			compareExclusive(t, form, read, takenAlone(t, ctx, conn, form.sql, relations))
		})
	}
}

// compareExclusive fails the test where Postgres did not take the locks the form expects, or where
// the census read others than Postgres took.
func compareExclusive(t *testing.T, form accessExclusiveForm, read, taken []string) {
	t.Helper()
	if !slices.Equal(taken, form.want) {
		t.Errorf("Postgres took ACCESS EXCLUSIVE on %v, want %v", taken, form.want)
	}
	if !slices.Equal(read, taken) {
		t.Errorf("the census reads ACCESS EXCLUSIVE on %v, Postgres took it on %v", read, taken)
	}
}

// takenAlone runs sql, which Postgres refuses inside a transaction block, on a session of its own
// while another holds ACCESS SHARE on every table, view and materialized view relations holds,
// and answers the relation its first request for ACCESS EXCLUSIVE on one of them waits for, with
// that request cancelled, or none where it ends without one (the test says how).
func takenAlone(t *testing.T, ctx context.Context, conn *pgx.Conn, sql string, relations map[uint32]exclusiveRelation) []string {
	t.Helper()
	var reads []string
	for oid, relation := range relations {
		if relation.owner == oid && strings.Contains("rpvm", relation.kind) {
			reads = append(reads, "select from "+relation.name+" limit 0")
		}
	}
	hold := func() (*pgx.Conn, pgx.Tx) {
		holder, err := pgx.ConnectConfig(ctx, conn.Config())
		if err != nil {
			t.Fatal(err)
		}
		tx, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, read := range reads {
			if _, err := tx.Exec(ctx, read); err != nil {
				t.Fatalf("hold ACCESS SHARE (%s): %v", read, err)
			}
		}
		return holder, tx
	}
	release := func(holder *pgx.Conn, tx pgx.Tx) {
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		holder.Close(ctx)
	}
	holder, holding := hold()
	defer func() { release(holder, holding) }()

	session, err := pgx.ConnectConfig(ctx, conn.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())
	pid := session.PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := session.Exec(ctx, sql)
		done <- err
	}()
	var taken []uint32
	cancelled := false
	err = testwait.Until(t, "the form to end or wait for ACCESS EXCLUSIVE", func() (error, bool) {
		select {
		case err := <-done:
			return err, true
		default:
		}
		if cancelled {
			return nil, false
		}
		var locktype, mode string
		var relation *uint32
		err := conn.QueryRow(ctx, `select locktype, mode, relation from pg_locks where pid = $1 and not granted`, pid).Scan(&locktype, &mode, &relation)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			t.Fatal(err)
		case locktype == "relation" && mode == "AccessExclusiveLock" && relation != nil:
			taken = append(taken, *relation)
			if _, err := conn.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
				t.Fatal(err)
			}
			cancelled = true
		case locktype == "virtualxid" || locktype == "transactionid":
			// The form waits for the holder's transaction to end: a new holder takes its place,
			// then the old one ends.
			next, nextHolding := hold()
			release(holder, holding)
			holder, holding = next, nextHolding
		default:
			t.Fatalf("the form waits for a %s %s lock, which the test does not expect", locktype, mode)
		}
		return nil, false
	})
	var pgErr *pgconn.PgError
	if err != nil && !(cancelled && errors.As(err, &pgErr) && pgErr.Code == queryCanceled) {
		t.Fatalf("run the form: %v", err)
	}
	return heldOwners(relations, taken)
}

// A statement whose parse node carries an unknown field is one the census cannot read every lock
// of: it answers no lock and says so, naming the statement as unread. The pinned parser writes no
// unknown field, so no SQL text builds such a node; the test hands the reader the node itself.
// For a kind that is read without a catalog read, the same node with no unknown field is the
// control: it is admitted.
func TestAStatementWhoseNodeTheCensusCannotReadIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind    string
		message func() protoreflect.Message
		wrap    func(protoreflect.Message) *pg_query.Node
		unread  string
		control bool
	}{
		{
			kind:    "RefreshMatViewStmt",
			message: func() protoreflect.Message { return (&pg_query.RefreshMatViewStmt{Concurrent: true}).ProtoReflect() },
			wrap: func(m protoreflect.Message) *pg_query.Node {
				return &pg_query.Node{Node: &pg_query.Node_RefreshMatViewStmt{RefreshMatViewStmt: m.Interface().(*pg_query.RefreshMatViewStmt)}}
			},
			unread: "a refresh materialized view that the census cannot read",
		},
		{
			kind:    "CommentStmt",
			message: func() protoreflect.Message { return (&pg_query.CommentStmt{Comment: "x"}).ProtoReflect() },
			wrap: func(m protoreflect.Message) *pg_query.Node {
				return &pg_query.Node{Node: &pg_query.Node_CommentStmt{CommentStmt: m.Interface().(*pg_query.CommentStmt)}}
			},
			unread:  "a statement that the census cannot read (CommentStmt)",
			control: true,
		},
		{
			kind:    "CreateSchemaStmt",
			message: func() protoreflect.Message { return (&pg_query.CreateSchemaStmt{Schemaname: "s"}).ProtoReflect() },
			wrap: func(m protoreflect.Message) *pg_query.Node {
				return &pg_query.Node{Node: &pg_query.Node_CreateSchemaStmt{CreateSchemaStmt: m.Interface().(*pg_query.CreateSchemaStmt)}}
			},
			unread:  "a create schema that the census cannot read",
			control: true,
		},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			reader := &exclusiveReader{indexes: map[string]rangeVar{}}
			m := row.message()
			raw := protowire.AppendTag(nil, maxFieldNumber(m.Descriptor())+1, protowire.VarintType)
			m.SetUnknown(protowire.AppendVarint(raw, 1))
			locks, unread, err := reader.statement(statement{node: row.kind, tree: row.wrap(m)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(locks) != 0 || !slices.Equal(unread, []string{row.unread}) {
				t.Errorf("statement = locks %v, unread %q, want no lock and %q", locks, unread, row.unread)
			}
			if !row.control {
				return
			}
			locks, unread, err = reader.statement(statement{node: row.kind, tree: row.wrap(row.message())}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(locks) != 0 || len(unread) != 0 {
				t.Errorf("control with no unknown field: statement = locks %v, unread %q, want neither", locks, unread)
			}
		})
	}
}

// Each row is a relation's name as regclass::text prints it, with the rangeVar, keyName and
// sanitized name the census reads it as.
func TestCensusRangeVarOfRegclass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		in        string
		want      rangeVar
		keyName   string
		sanitized string
	}{
		{in: "asks_ref", want: rangeVar{Relname: "asks_ref"}, keyName: "asks_ref", sanitized: `"asks_ref"`},
		{in: `"order"`, want: rangeVar{Relname: "order"}, keyName: "order", sanitized: `"order"`},
		{in: `"AsksRef"`, want: rangeVar{Relname: "AsksRef"}, keyName: "asksref", sanitized: `"AsksRef"`},
		{in: `myschema."AsksRef"`, want: rangeVar{Schemaname: "myschema", Relname: "AsksRef"}, keyName: "myschema.asksref", sanitized: `"myschema"."AsksRef"`},
		{in: `"my""tbl"`, want: rangeVar{Relname: `my"tbl`}, keyName: `my"tbl`, sanitized: `"my""tbl"`},
		{in: `"my.tbl"`, want: rangeVar{Relname: "my.tbl"}, keyName: "my.tbl", sanitized: `"my.tbl"`},
		{in: `public."order"`, want: rangeVar{Schemaname: "public", Relname: "order"}, keyName: "order", sanitized: `"public"."order"`},
		{in: `"Public"."AsksRef"`, want: rangeVar{Schemaname: "Public", Relname: "AsksRef"}, keyName: "public.asksref", sanitized: `"Public"."AsksRef"`},
	} {
		got := rangeVarOfRegclass(row.in)
		if got != row.want {
			t.Errorf("rangeVarOfRegclass(%q) = %+v, want %+v", row.in, got, row.want)
		}
		if got.keyName() != row.keyName {
			t.Errorf("rangeVarOfRegclass(%q).keyName() = %q, want %q", row.in, got.keyName(), row.keyName)
		}
		if got.sanitized() != row.sanitized {
			t.Errorf("rangeVarOfRegclass(%q).sanitized() = %q, want %q", row.in, got.sanitized(), row.sanitized)
		}
	}
}
