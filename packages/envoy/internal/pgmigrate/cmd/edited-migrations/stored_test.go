package main

//ci:reads packages/envoy/internal/dispatch/tables/baseline/functions.txt The owner check admits the writes of another owner's trigger function that the functions baseline lists.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// treeBaselines is this tree's functions baseline, as the base's and the head's, which TestMain
// reads (readTreeFunctionBaseline).
var treeBaselines functionBaselines

// readTreeFunctionBaseline reads this tree's functions baseline, as tables' tests read it.
func readTreeFunctionBaseline() (tables.Baseline, error) {
	file, err := os.Open(path.Join("../../../../../..", tables.BaselineDir, tables.FunctionBaselineFile))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return tables.ParseBaselineFile(tables.FunctionBaselineFile, file, nil)
}

// PostgreSQL runs what the catalog holds for each relation a statement reads or writes: the query
// of a view and of a materialized view, the policies of a table it reads, the partition-key
// expressions of a partitioned table and its partitions, and, for a table it writes and each table
// a foreign key cascades the write to, its column defaults, generated columns, check constraints,
// the check constraints of its columns' domains, its triggers, its index expressions and
// predicates, and its rules' actions; a REINDEX and an ALTER TABLE … VALIDATE CONSTRAINT run a
// table's index expressions and check constraints. For each, a file that runs another owner's write
// or a search_path change through it is refused, and the rows of another owner's table stay as they
// were; a file that runs the owner's own function through it passes. The function of a trigger that
// another owner owns runs as that owner's: it passes where everything its body writes is that
// owner's, and a function the rules cannot read is refused by its name.
func TestWhatARelationRunsIsJudgedAsTheStatementsOwn(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
		create table issues (id int);
		create table events (id int);
		create table agent_rows (id int);
		create table issues_clearing (id int);
		create table issues_pathed (id int);
		create table issues_noted (id int);
		create function public.graph_clear_events() returns trigger language plpgsql as $$ begin delete from public.events; return new; end $$;
		create function public.graph_set_path() returns trigger language plpgsql as $$ begin perform pg_catalog.set_config('search_path', 'public, pg_temp', false); return new; end $$;
		create function public.agents_note() returns trigger language plpgsql as $$ begin insert into public.agent_rows values (new.id); return new; end $$;
		create trigger graph_clear after insert on public.issues_clearing for each row execute function public.graph_clear_events();
		create trigger graph_path after insert on public.issues_pathed for each row execute function public.graph_set_path();
		create trigger agents_note after insert on public.issues_noted for each row execute function public.agents_note();
		create function public.graph_internal(int) returns int language internal immutable as 'int4inc';
		create view public.graph_counts as select public.graph_internal(1) as n;
		create function public.graph_clear() returns int language sql as $$ delete from public.events returning 1 $$;
		create materialized view public.issues_cleared as select public.graph_clear() as n with no data;
		create table issues_parent (id int primary key);
		create table issues_child (id int, parent int references issues_parent (id) on delete cascade);
		create trigger graph_child_clear after delete on public.issues_child for each row execute function public.graph_clear_events();
		insert into issues_parent values (1);
		insert into issues_child values (1, 1);
		create table issues_defaulted_parent (id int primary key);
		create table issues_defaulted_child (id int, parent int default public.graph_clear() references issues_defaulted_parent (id) on delete set default);
		insert into issues_defaulted_parent values (1), (2);
		insert into issues_defaulted_child values (1, 2);
		create table issues_own_parent (id int primary key);
		create table issues_own_child (id int, parent int references issues_own_parent (id) on delete cascade);
		create function public.issues_own_note() returns trigger language plpgsql set search_path = public as $$ begin update public.issues set id = id; return old; end $$;
		create trigger issues_own_note after delete on public.issues_own_child for each row execute function public.issues_own_note();
		insert into issues_own_parent values (1);
		insert into issues_own_child values (1, 1);
		create table issues_noted_parent (id int primary key);
		create table issues_noted_child (id int, parent int references issues_noted_parent (id) on delete cascade);
		create trigger agents_child_note after delete on public.issues_noted_child for each row execute function public.agents_note();
		insert into issues_noted_parent values (1);
		insert into issues_noted_child values (1, 1);
		create table issues_changed_parent (id int primary key);
		create table issues_changed_child (id int, parent int references issues_changed_parent (id) on update cascade on delete set null);
		create trigger graph_changed_clear after update on public.issues_changed_child for each row execute function public.graph_clear_events();
		insert into issues_changed_parent values (1);
		insert into issues_changed_child values (1, 1);
		create table issues_changed_own_parent (id int primary key);
		create table issues_changed_own_child (id int, parent int references issues_changed_own_parent (id) on update cascade on delete set null);
		create trigger agents_changed_note after update on public.issues_changed_own_child for each row execute function public.agents_note();
		insert into issues_changed_own_parent values (1);
		insert into issues_changed_own_child values (1, 1);
		create table issues_internal (id int);
		create function public.graph_internal_trigger() returns trigger language internal as 'suppress_redundant_updates_trigger';
		create trigger graph_internal_trigger before update on public.issues_internal for each row execute function public.graph_internal_trigger();
		create domain public.issues_cleared_id as int check (public.graph_clear() is null or value > 0);
		create table issues_domain_cleared (id public.issues_cleared_id);
		create function public.issues_touched() returns int language sql as $$ update public.issues set id = id returning 1 $$;
		create domain public.issues_touched_id as int check (public.issues_touched() is null or value > 0);
		create table issues_domain_touched (id public.issues_touched_id);`})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "agent_rows": "agents",
		"issues_clearing": "issues", "issues_pathed": "issues", "issues_noted": "issues", "issues_parent": "issues", "issues_child": "issues",
		"issues_defaulted_parent": "issues", "issues_defaulted_child": "issues", "issues_own_parent": "issues", "issues_own_child": "issues",
		"issues_noted_parent": "issues", "issues_noted_child": "issues",
		"issues_changed_parent": "issues", "issues_changed_child": "issues", "issues_changed_own_parent": "issues", "issues_changed_own_child": "issues",
		"issues_internal":       "issues",
		"issues_domain_cleared": "issues", "issues_domain_touched": "issues"})
	for function, owner := range map[string]string{"graph_clear_events": "graph", "graph_set_path": "graph", "agents_note": "agents",
		"graph_internal": "graph", "graph_internal_trigger": "graph", "graph_clear": "graph", "issues_own_note": "issues", "issues_touched": "issues"} {
		records.FunctionOwners[function] = owner
	}
	records.ViewOwners["graph_counts"] = "graph"
	records.ViewOwners["issues_cleared"] = "issues"
	records.TypeOwners["issues_cleared_id"] = "issues"
	records.TypeOwners["issues_touched_id"] = "issues"
	ctx := context.Background()
	template, err := scratch.template(ctx, history)
	if err != nil {
		t.Fatal(err)
	}
	const (
		pathRefusal  = "it changes search_path and runs another command"
		writeRefusal = `owner "issues" cannot write or alter table "events", owned by "platform"`
		// issues_del_ev deletes from events, which the file's temporary table holds until the file
		// drops it, and issues_touch writes the owner's own table.
		clearEvents = `create function public.issues_del_ev() returns int language sql as $$ delete from events returning 1 $$;
			`
		touchIssues = `create function public.issues_touch() returns int language sql as $$ update public.issues set id = id returning 1 $$;
			`
		// A generated column, an index expression and an index predicate call only immutable
		// functions, which cannot write rows but can change search_path.
		changePath = `create function public.issues_path(int) returns text language sql immutable as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', false) $$;
			`
		plusOne = `create function public.issues_plus(int) returns int language sql immutable as $$ select $1 + 1 $$;
			`
		// issues_path_local changes search_path for the rest of the transaction alone, so the index
		// it builds with the table's row leaves the file's later statements their own path.
		changeLocalPath = `create function public.issues_path_local(int) returns text language sql immutable as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', true) $$;
			`
		dropTemporary = `
			drop table pg_temp.events;
			`
		writeThenDelete = `
			do $$ begin insert into public.issues_target values (1); delete from events; end $$;`
		rewriteTable = `create unlogged table public.issues_target (id int, spare int, value int, generated int generated always as (value + 1) stored);
			insert into public.issues_target (id, value) values (1, 1);
			create index issues_target_sort on public.issues_target (id);
			`
		pathIndex = changeLocalPath + rewriteTable +
			`create index issues_target_expr on public.issues_target ((public.issues_path_local(id)));
			`
		ownIndex = plusOne + rewriteTable +
			`create index issues_target_expr on public.issues_target ((public.issues_plus(id)));
			`
	)
	type storedRow struct {
		name, sql string
		refusal   string // Text the refusal holds, or "" where the file passes.
	}
	rows := []storedRow{
		{"a view whose query calls a write of another owner's table", clearEvents +
			`create view public.issues_view as select public.issues_del_ev() as n;` + dropTemporary +
			`select * from public.issues_view;`, writeRefusal},
		{"a view whose query calls the owner's function", touchIssues +
			`create view public.issues_view as select public.issues_touch() as n;
			select * from public.issues_view;`, ""},
		{"a block reads a view whose query calls set_config, then runs another command",
			`create view public.issues_view as select pg_catalog.set_config('search_path', 'public, pg_temp', false) as p;
			do $$ begin perform * from public.issues_view; delete from events; end $$;`, pathRefusal},
		{"a statement reads a view whose query calls set_config",
			`create view public.issues_view as select pg_catalog.set_config('search_path', 'public, pg_temp', false) as p;
			select * from public.issues_view;`, ""},
		{"XML table_to_xml with a literal writing view is refused by name", touchIssues +
			`create view public.issues_view as select public.issues_touch() as n;` + dropTemporary +
			`select pg_catalog.table_to_xml('public.issues_view', true, false, '');`, "built-in pg_catalog.table_to_xml is not allowed:"},
		{"XML table_to_xml with a literal read-only table is refused by name",
			`select table_to_xml('public.issues'::regclass, true, false, '');`, "built-in table_to_xml is not allowed:"},
		{"XML table_to_xml in a block is refused by name",
			`create view public.issues_view as select pg_catalog.set_config('search_path', 'public, pg_temp', false) as p;
			do $$ begin perform pg_catalog.table_to_xml('public.issues_view', true, false, ''); perform 1; end $$;`, "built-in pg_catalog.table_to_xml is not allowed:"},
		{"XML table_to_xmlschema is refused by name",
			`select pg_catalog.table_to_xmlschema('public.issues', true, false, '');`, "built-in pg_catalog.table_to_xmlschema is not allowed:"},
		{"XML table_to_xml_and_xmlschema is refused by name",
			`select pg_catalog.table_to_xml_and_xmlschema('public.issues', true, false, '');`, "built-in pg_catalog.table_to_xml_and_xmlschema is not allowed:"},
		{"XML schema_to_xml is refused by name",
			`select pg_catalog.schema_to_xml('public', true, false, '');`, "built-in pg_catalog.schema_to_xml is not allowed:"},
		{"XML schema_to_xmlschema is refused by name",
			`select pg_catalog.schema_to_xmlschema('public', true, false, '');`, "built-in pg_catalog.schema_to_xmlschema is not allowed:"},
		{"XML schema_to_xml_and_xmlschema is refused by name",
			`select pg_catalog.schema_to_xml_and_xmlschema('public', true, false, '');`, "built-in pg_catalog.schema_to_xml_and_xmlschema is not allowed:"},
		{"XML database_to_xml is refused by name",
			`select pg_catalog.database_to_xml(true, false, '');`, "built-in pg_catalog.database_to_xml is not allowed:"},
		{"XML database_to_xmlschema is refused by name",
			`select pg_catalog.database_to_xmlschema(true, false, '');`, "built-in pg_catalog.database_to_xmlschema is not allowed:"},
		{"XML database_to_xml_and_xmlschema is refused by name",
			`select pg_catalog.database_to_xml_and_xmlschema(true, false, '');`, "built-in pg_catalog.database_to_xml_and_xmlschema is not allowed:"},
		{"XML query_to_xml is refused by name",
			`select pg_catalog.query_to_xml('delete from public.events', true, false, '');`, "built-in pg_catalog.query_to_xml is not allowed:"},
		{"XML query_to_xmlschema is refused by name",
			`select pg_catalog.query_to_xmlschema('select 1', true, false, '');`, "built-in pg_catalog.query_to_xmlschema is not allowed:"},
		{"XML query_to_xml_and_xmlschema is refused by name",
			`select pg_catalog.query_to_xml_and_xmlschema('select 1', true, false, '');`, "built-in pg_catalog.query_to_xml_and_xmlschema is not allowed:"},
		{"XML cursor_to_xml is refused by name",
			`do $$ declare c refcursor; begin open c for select 1; perform pg_catalog.cursor_to_xml(c, 1, true, false, ''); end $$;`, "built-in pg_catalog.cursor_to_xml is not allowed:"},
		{"XML cursor_to_xmlschema is refused by name",
			`do $$ declare c refcursor; begin open c for select 1; perform pg_catalog.cursor_to_xmlschema(c, true, false, ''); end $$;`, "built-in pg_catalog.cursor_to_xmlschema is not allowed:"},
		{"XML ts_stat is refused by name",
			`select * from pg_catalog.ts_stat('select to_tsvector(''a'')');`, "built-in pg_catalog.ts_stat is not allowed:"},
		{"XML ts_rewrite query overload is refused by name",
			`select pg_catalog.ts_rewrite('a'::tsquery, 'select ''a''::tsquery, ''b''::tsquery');`, "built-in pg_catalog.ts_rewrite is not allowed:"},
		{"XML ts_rewrite tsquery overload is refused by name",
			`select pg_catalog.ts_rewrite('a'::tsquery, 'a'::tsquery, 'b'::tsquery);`, "built-in pg_catalog.ts_rewrite is not allowed:"},
		{"partition satisfies_hash_partition is refused by name",
			`create table public.issues_hp (id int) partition by hash (id);
			select satisfies_hash_partition('public.issues_hp'::regclass, 2, 0, 1);`, "built-in satisfies_hash_partition is not allowed:"},
		{"partition pg_get_partition_constraintdef is refused by name",
			`create table public.issues_pt (id int) partition by list (id);
			create table public.issues_pt_1 partition of public.issues_pt for values in (1);
			select pg_get_partition_constraintdef('public.issues_pt_1'::regclass);`, "built-in pg_get_partition_constraintdef is not allowed:"},
		{"XML a decoy user overload does not hide an unqualified table_to_xml", touchIssues +
			`create function public.table_to_xml(int) returns int language sql as $$ select $1 $$;
			create view public.issues_view as select public.issues_touch() as n;` + dropTemporary +
			`select table_to_xml('public.issues_view', true, false, '');`, "built-in table_to_xml is not allowed:"},
		{"XML a schema-qualified user function with an export's name passes",
			`create function public.table_to_xml(text) returns text language sql as $$ select $1 $$;
			select public.table_to_xml('ok');`, ""},
		{"XML a schema-qualified user function with an export's name still has its body judged", clearEvents +
			`create function public.table_to_xml(int) returns int language sql as $$ select public.issues_del_ev() $$;` + dropTemporary +
			`select public.table_to_xml(1);`, writeRefusal},
		{"XML fixed-catalog stable built-ins remain allowed",
			`create view public.issues_view as select 1 as n;
			select pg_catalog.pg_get_viewdef('public.issues_view'::regclass), pg_catalog.col_description('public.issues'::regclass, 1), pg_catalog.current_database();`, ""},
		{"a nested view whose inner query writes another owner's table", clearEvents +
			`create view public.issues_inner as select public.issues_del_ev() as n;
			create view public.issues_view as select * from public.issues_inner;` + dropTemporary +
			`select * from public.issues_view;`, writeRefusal},
		{"a nested view whose inner query calls the owner's function", touchIssues +
			`create view public.issues_inner as select public.issues_touch() as n;
			create view public.issues_view as select * from public.issues_inner;
			select * from public.issues_view;`, ""},
		// PostgreSQL refreshes a materialized view under the search_path pg_catalog, pg_temp, so the
		// query reaches another owner's table by a qualified name: through graph's graph_clear.
		{"a refresh of a materialized view whose query calls a write of another owner's table",
			`refresh materialized view public.issues_cleared;`, writeRefusal},
		{"a refresh of a materialized view whose query calls the owner's function", touchIssues +
			`create materialized view public.issues_mat as select public.issues_touch() as n with no data;
			refresh materialized view public.issues_mat;`, ""},
		{"a read of a table whose policy calls a write of another owner's table", clearEvents +
			`create table public.issues_target (id int);
			insert into public.issues_target values (1);
			create policy issues_target_read on public.issues_target using (public.issues_del_ev() is null);
			alter table public.issues_target enable row level security, force row level security;` + dropTemporary +
			`select * from public.issues_target;`, writeRefusal},
		{"a read of a table whose policy calls the owner's function", touchIssues +
			`create table public.issues_target (id int);
			insert into public.issues_target values (1);
			create policy issues_target_read on public.issues_target using (public.issues_touch() is null);
			alter table public.issues_target enable row level security, force row level security;
			select * from public.issues_target;`, ""},
		{"a write fills a default that calls a write of another owner's table", clearEvents +
			`create table public.issues_target (id int default public.issues_del_ev());` + dropTemporary +
			`insert into public.issues_target default values;`, writeRefusal},
		{"a write fills a default that calls the owner's function", touchIssues +
			`create table public.issues_target (id int default public.issues_touch());
			insert into public.issues_target default values;`, ""},
		{"a block writes a generated column that calls set_config, then runs another command", changePath +
			`create table public.issues_target (id int, path text generated always as (public.issues_path(id)) stored);` + writeThenDelete, pathRefusal},
		{"a block writes a generated column that calls the owner's function", plusOne +
			`create table public.issues_target (id int, next int generated always as (public.issues_plus(id)) stored);` + writeThenDelete, ""},
		{"a write checks a constraint that calls a write of another owner's table", clearEvents +
			`create table public.issues_target (id int check (public.issues_del_ev() is null or id > 0));` + dropTemporary +
			`insert into public.issues_target values (1);`, writeRefusal},
		{"a write checks a constraint that calls the owner's function", touchIssues +
			`create table public.issues_target (id int check (public.issues_touch() is null or id > 0));
			insert into public.issues_target values (1);`, ""},
		// An added migration creates no domain and uses none, so the base holds the domains and the
		// tables whose columns are of them: graph's graph_clear deletes from platform's events.
		{"a write checks a domain constraint that calls a write of another owner's table",
			`insert into public.issues_domain_cleared values (1);`, writeRefusal},
		{"a write checks a domain constraint that calls the owner's function",
			`insert into public.issues_domain_touched values (1);`, ""},
		{"a write fires another owner's trigger whose function writes a third owner's table",
			`insert into public.issues_clearing values (1);`, `owner "graph" cannot write or alter table "events", owned by "platform"`},
		{"a block fires another owner's trigger whose function calls set_config, then runs another command",
			`do $$ begin insert into public.issues_pathed values (1); delete from events; end $$;`, pathRefusal},
		{"a write fires another owner's trigger whose function writes that owner's table",
			`insert into public.issues_noted values (1);`, ""},
		{"a stored body writes a table whose foreign trigger writes a third owner's table",
			`create function public.issues_stored() returns void language sql as $$ insert into public.issues_clearing values (1) $$;
			create table public.issues_end_marker (id int);`, `cannot read SQL body: owner "graph" cannot write or alter table "events", owned by "platform"`},
		{"a stored body writes a table whose foreign trigger writes only its owner's table",
			`create function public.issues_stored() returns void language sql as $$ insert into public.issues_noted values (1) $$;
			create table public.issues_end_marker (id int);`, ""},
		{"a stored body deletes through a cascade whose foreign trigger writes a third owner's table",
			`create function public.issues_stored() returns void language sql as $$ delete from public.issues_parent $$;
			create table public.issues_end_marker (id int);`, `cannot read SQL body: owner "graph" cannot write or alter table "events", owned by "platform"`},
		{"a stored body deletes through a cascade whose foreign trigger writes only its owner's table",
			`create function public.issues_stored() returns void language sql as $$ delete from public.issues_noted_parent $$;
			create table public.issues_end_marker (id int);`, ""},
		{"a trigger WHEN expression calls a write of another owner's table", clearEvents +
			`create trigger issues_when before insert on public.issues for each row
			when (public.issues_del_ev() is null) execute function public.issues_own_note();` + dropTemporary +
			`insert into public.issues values (1);`, writeRefusal},
		{"a trigger WHEN expression calls the owner's function", touchIssues +
			`create trigger issues_when before insert on public.issues for each row
			when (public.issues_touch() is null) execute function public.issues_own_note();
			insert into public.issues values (1);`, ""},
		{"a block writes an index expression that calls set_config, then runs another command", changePath +
			`create table public.issues_target (id int);
			create index issues_target_path on public.issues_target ((public.issues_path(id)));` + writeThenDelete, pathRefusal},
		{"a block writes an index expression that calls the owner's function", plusOne +
			`create table public.issues_target (id int);
			create index issues_target_next on public.issues_target ((public.issues_plus(id)));` + writeThenDelete, ""},
		{"a block writes an index predicate that calls set_config, then runs another command", changePath +
			`create table public.issues_target (id int);
			create index issues_target_path on public.issues_target (id) where public.issues_path(id) is not null;` + writeThenDelete, pathRefusal},
		{"a block writes an index predicate that calls the owner's function", plusOne +
			`create table public.issues_target (id int);
			create index issues_target_next on public.issues_target (id) where public.issues_plus(id) > 0;` + writeThenDelete, ""},
		{"a write runs a rule whose action calls a write of another owner's table", clearEvents +
			`create table public.issues_target (id int);
			create table public.issues_log (n int);
			create rule issues_target_log as on insert to public.issues_target do also insert into public.issues_log values (public.issues_del_ev());` + dropTemporary +
			`insert into public.issues_target values (1);`, writeRefusal},
		{"a write runs a rule whose action calls the owner's function", touchIssues +
			`create table public.issues_target (id int);
			create table public.issues_log (n int);
			create rule issues_target_log as on insert to public.issues_target do also insert into public.issues_log values (public.issues_touch());
			insert into public.issues_target values (1);`, ""},
		{"a read of a view whose query calls a function of a language the check cannot read",
			`select * from public.graph_counts;`, "cannot read the effects of function graph_internal: its body is in language internal"},
		{"a write fills write-free built-in defaults",
			`create table public.issues_target (id uuid default gen_random_uuid());
			alter table public.issues_target add column at timestamptz default clock_timestamp();
			insert into public.issues_target default values;`, ""},
		{"a delete cascades to a table whose trigger's function, another owner's, writes a third owner's table",
			`delete from public.issues_parent;`, `owner "graph" cannot write or alter table "events", owned by "platform"`},
		{"a delete sets a default, which calls a write of another owner's table",
			`delete from public.issues_defaulted_parent where id = 2;`, writeRefusal},
		{"a delete cascades to the owner's table, whose trigger's function is the owner's",
			`delete from public.issues_own_parent;`, ""},
		{"reach a foreign trigger in an unreadable language is refused by name",
			`update public.issues_internal set id = id;`, "cannot read the effects of function graph_internal_trigger: its body is in language internal"},
		{"reach a policy WITH CHECK calls another owner's write", clearEvents +
			`create table public.issues_target (id int);
			create policy issues_check on public.issues_target for insert with check (public.issues_del_ev() is null);
			alter table public.issues_target enable row level security, force row level security;` + dropTemporary +
			`insert into public.issues_target values (1);`, writeRefusal},
		{"reach a policy WITH CHECK calls the owner's function", touchIssues +
			`create table public.issues_target (id int);
			create policy issues_check on public.issues_target for insert with check (public.issues_touch() is null);
			alter table public.issues_target enable row level security, force row level security;
			insert into public.issues_target values (1);`, ""},
		{"reach an inherited child's own constraint calls another owner's write", clearEvents +
			`create table public.issues_target (id int);
			create table public.issues_inherited (check (public.issues_del_ev() is null or id > 0)) inherits (public.issues_target);
			insert into public.issues_inherited values (1);` + dropTemporary +
			`update public.issues_target set id = id;`, writeRefusal},
		{"reach an inherited child's own constraint calls the owner's function", touchIssues +
			`create table public.issues_target (id int);
			create table public.issues_inherited (check (public.issues_touch() is null or id > 0)) inherits (public.issues_target);
			insert into public.issues_inherited values (1);
			update public.issues_target set id = id;`, ""},
		{"reach a routed partition's own constraint calls another owner's write", clearEvents +
			`create table public.issues_target (id int) partition by range (id);
			create table public.issues_partition partition of public.issues_target for values from (0) to (10);
			alter table public.issues_partition add constraint issues_partition_check check (public.issues_del_ev() is null or id > 0);` + dropTemporary +
			`insert into public.issues_target values (1);`, writeRefusal},
		{"reach a routed partition's own constraint calls the owner's function", touchIssues +
			`create table public.issues_target (id int) partition by range (id);
			create table public.issues_partition partition of public.issues_target for values from (0) to (10);
			alter table public.issues_partition add constraint issues_partition_check check (public.issues_touch() is null or id > 0);
			insert into public.issues_target values (1);`, ""},
		{"a block inserts into a partitioned table whose partition-key expression calls set_config, then runs another command",
			`create function public.issues_part_path(int) returns text language sql immutable as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', false) $$;
			create table public.issues_pt (id int) partition by list ((public.issues_part_path(id)));
			create table public.issues_pt_1 partition of public.issues_pt for values in ('public, pg_temp');
			do $$ begin insert into public.issues_pt values (1); delete from events; end $$;`, pathRefusal},
		{"a block inserts directly into a child partition whose parent's partition-key expression calls set_config, then runs another command",
			`create function public.issues_part_path(int) returns text language sql immutable as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', false) $$;
			create table public.issues_pt (id int) partition by list ((public.issues_part_path(id)));
			create table public.issues_pt_1 partition of public.issues_pt for values in ('public, pg_temp');
			do $$ begin insert into public.issues_pt_1 values (1); delete from events; end $$;`, pathRefusal},
		{"a block inserts into a partitioned table whose partition-key expression calls the owner's function", plusOne +
			`create table public.issues_pt (id int) partition by list ((public.issues_plus(id)));
			create table public.issues_pt_1 partition of public.issues_pt for values in (2);
			do $$ begin insert into public.issues_pt values (1); delete from events; end $$;`, ""},
		{"reach REFRESH rebuilds a path-changing index", changeLocalPath +
			`create materialized view public.issues_mat as select 1 as id with no data;
			create index issues_mat_expr on public.issues_mat ((public.issues_path_local(id)));
			do $$ begin refresh materialized view public.issues_mat; perform 1; end $$;`, pathRefusal},
		{"reach REFRESH rebuilds an index calling the owner's function", plusOne +
			`create materialized view public.issues_mat as select 1 as id with no data;
			create index issues_mat_expr on public.issues_mat ((public.issues_plus(id)));
			do $$ begin refresh materialized view public.issues_mat; perform 1; end $$;`, ""},
		{"a block reindexes an index whose expression calls set_config, then runs another command", changeLocalPath +
			`create table public.issues_target (id int);
			insert into public.issues_target values (1);
			create index issues_target_path on public.issues_target ((public.issues_path_local(id)));
			do $$ begin reindex index public.issues_target_path; delete from events; end $$;`, pathRefusal},
		{"a block reindexes an index whose expression calls the owner's function", plusOne +
			`create table public.issues_target (id int);
			insert into public.issues_target values (1);
			create index issues_target_next on public.issues_target ((public.issues_plus(id)));
			do $$ begin reindex index public.issues_target_next; delete from events; end $$;`, ""},
		{"a validation of a check constraint that calls a write of another owner's table", clearEvents +
			`create table public.issues_target (id int);
			insert into public.issues_target values (1);
			alter table public.issues_target add constraint issues_target_check check (public.issues_del_ev() is null or id > 0) not valid;` + dropTemporary +
			`alter table public.issues_target validate constraint issues_target_check;`, writeRefusal},
		{"a validation of a check constraint that calls the owner's function", touchIssues +
			`create table public.issues_target (id int);
			insert into public.issues_target values (1);
			alter table public.issues_target add constraint issues_target_check check (public.issues_touch() is null or id > 0) not valid;
			alter table public.issues_target validate constraint issues_target_check;`, ""},
	}
	for _, command := range []struct{ name, sql string }{
		{"UPDATE FROM", `update public.issues set id = v.n from public.issues_view v;`},
		{"DELETE USING", `delete from public.issues using public.issues_view v where issues.id = v.n;`},
		{"MERGE USING", `merge into public.issues i using public.issues_view v on i.id = v.n when matched then update set id = v.n;`},
	} {
		rows = append(rows,
			storedRow{"reach " + command.name + " reads a writing view", clearEvents +
				`create view public.issues_view as select public.issues_del_ev() as n;` + dropTemporary + command.sql, writeRefusal},
			storedRow{"reach " + command.name + " reads the owner's view", touchIssues +
				`create view public.issues_view as select public.issues_touch() as n;` + command.sql, ""})
	}
	for _, command := range []struct{ name, sql string }{
		{"ALTER COLUMN TYPE", `alter table public.issues_target alter column spare type bigint;`},
		{"SET EXPRESSION", `alter table public.issues_target alter column generated set expression as (value + 2);`},
		{"ADD COLUMN DEFAULT", `alter table public.issues_target add column at timestamptz default clock_timestamp();`},
		{"SET LOGGED", `alter table public.issues_target set logged;`},
		// Stock PostgreSQL has only heap. SET ACCESS METHOD heap on a heap does not rewrite
		// rows; the check deliberately judges its possible rebuild effects conservatively.
		{"SET ACCESS METHOD conservative judgment", `alter table public.issues_target set access method heap;`},
		{"REINDEX TABLE", `reindex table public.issues_target;`},
		{"CLUSTER", `cluster public.issues_target using issues_target_sort;`},
	} {
		rows = append(rows,
			storedRow{"reach " + command.name + " reads a path-changing index", pathIndex +
				`do $$ begin ` + command.sql + ` perform 1; end $$;`, pathRefusal},
			storedRow{"reach " + command.name + " reads an index calling the owner's function", ownIndex +
				`do $$ begin ` + command.sql + ` perform 1; end $$;`, ""})
	}
	for _, command := range []struct{ name, sql string }{
		{"ON UPDATE CASCADE", `update public.%s set id = 2 where id = 1;`},
		{"SET NULL", `delete from public.%s where id = 1;`},
		{"ON CONFLICT DO UPDATE", `insert into public.%s values (1) on conflict (id) do update set id = 2;`},
		{"MERGE cascade", `merge into public.%s p using (values (1)) s(id) on p.id = s.id when matched then update set id = 2;`},
	} {
		rows = append(rows,
			storedRow{"reach " + command.name + " fires a foreign trigger writing a third owner's table",
				fmt.Sprintf(command.sql, "issues_changed_parent"), `owner "graph" cannot write or alter table "events", owned by "platform"`},
			storedRow{"reach " + command.name + " fires a foreign trigger writing only its owner's table",
				fmt.Sprintf(command.sql, "issues_changed_own_parent"), ""})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, sentinel := range []bool{false, true} {
				name := "empty"
				if sentinel {
					name = "sentinels"
				}
				t.Run(name, func(t *testing.T) {
					run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := run.close(); err != nil {
							t.Error(err)
						}
					}()
					if err := run.markBase(ctx, records, records); err != nil {
						t.Fatal(err)
					}
					var want []int32
					if sentinel {
						if err := judgeNonTransactional(t, ctx, run, records, "20000000000000_sentinels.up.sql", "-- owner: platform\ninsert into public.events values (41), (42);"); err != nil {
							t.Fatalf("earlier platform file: %v", err)
						}
						want = []int32{41, 42}
					}
					err = judgeNonTransactional(t, ctx, run, records, testFile, "-- owner: issues\ncreate temp table events (id int);\n"+row.sql)
					if row.refusal != "" {
						if err == nil || !strings.Contains(err.Error(), row.refusal) {
							t.Errorf("refusal = %v, want a refusal holding %q", err, row.refusal)
						}
					} else if err != nil {
						t.Errorf("valid file refused: %v", err)
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					if strings.HasPrefix(row.name, "a stored body") {
						var reachedEnd bool
						if err := conn.QueryRow(ctx, `select to_regclass('public.issues_end_marker') is not null
							and to_regprocedure('public.issues_stored()') is not null`).Scan(&reachedEnd); err != nil {
							t.Fatal(err)
						}
						if !reachedEnd {
							t.Error("the stored-body file did not execute its last statement before its end judgment")
						}
					}
					var got []int32
					if err := conn.QueryRow(ctx, "select array_agg(id order by id) from public.events").Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Errorf("public.events after the check = %v, want unchanged sentinel rows %v", got, want)
					}
				})
			}
		})
	}
}

// On the shipped schema, a platform file's insert into events fires events_session_title, which
// agents owns and whose body writes agents' session_titles: the file passes. An issues file's write
// of issues fires the triggers of issues whose functions search and graph own, and passes. A posts
// file's insert into messages fires search's messages_search_items_queue, whose write of graph's
// question_owner_revisions the functions baseline lists: the file passes.
func TestAShippedTriggerOfAnotherOwnerRunsAsItsOwner(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	checkRows(t, []fileRow{
		{"a platform insert into events fires events_session_title", history, records, records,
			`-- owner: platform
			insert into events (seq, type, actor, payload, notify)
			values (1, 'message.created', '{"kind": "session", "id": "s-1", "origin": {"session_title": "A title"}}', '{}', false);`, ""},
		{"an issues update of issues fires the triggers of other owners on issues", history, records, records,
			`-- owner: issues
			update issues set title = title where false;`, ""},
		{"a posts insert into messages fires messages_search_items_queue", history, records, records,
			`-- owner: posts
			insert into messages (author, body, target) values ('{}', 'A message', 'session:s-1');`, ""},
	})
}

// The body of another owner's trigger function may write a table of a third owner that the
// functions baselines of both the base and the head list for that function, as both list
// messages_search_items_queue's write of question_owner_revisions. A write the line does not list
// is refused, and so is a listed write where the head's baseline alone holds the line: a pull
// request cannot add a line to admit its own file's write.
func TestTheFunctionsBaselineAdmitsAKnownWriteOfAnotherOwnersTrigger(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := func(body string) []pgmigrate.Migration {
		return loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
			create table messages (id int);
			create table question_owner_revisions (id int);
			create table events (id int);
			create function public.messages_search_items_queue() returns trigger language plpgsql as $$ begin ` + body + ` return new; end $$;
			create trigger messages_search_items_queue after insert on public.messages for each row execute function public.messages_search_items_queue();`})
	}
	records := recordSet(all, map[string]string{versionTable: "platform", "messages": "posts", "question_owner_revisions": "graph", "events": "platform"})
	records.FunctionOwners["messages_search_items_queue"] = "search"
	known := base(`insert into public.question_owner_revisions values (new.id);`)
	unlisted := base(`insert into public.question_owner_revisions values (new.id); delete from public.events;`)
	const insert = "-- owner: posts\ninsert into public.messages values (1);"
	checkRows(t, []fileRow{
		{"a write the baselines list", known, records, records, insert, ""},
		{"a write the baselines do not list", unlisted, records, records, insert, `owner "search" cannot write or alter table "events", owned by "platform"`},
	})
	// Its owner's change of the function runs as the owner's role on the function lent to it, which
	// then goes back to its execution role as SECURITY DEFINER, so a later write that fires it keeps
	// the listed write.
	const change = "20000000000001_change.up.sql"
	const write = "20000000000002_insert.up.sql"
	checkFiles(t, known, records, records, []filesRow{
		{"its owner changes it, and it keeps its listed write", map[string]string{
			change: "-- owner: search\nalter function public.messages_search_items_queue() cost 101;",
			write:  insert,
		}, map[string]string{change: "", write: ""}},
	})
	t.Run("a write the head's baseline alone lists", func(t *testing.T) {
		result := checkAddedMigrations(t.Context(), testDir, known, loadTestMigrations(t, map[string]string{testFile: insert}), records, records,
			functionBaselines{head: treeBaselines.head}, nil)
		if result.err != nil {
			t.Fatalf("the check could not be taken: %v", result.err)
		}
		judgeFile(t, result, `owner "search" cannot write or alter table "question_owner_revisions", owned by "graph"`)
	})
}

// The loader takes the base's allowance from git and the head's from the working tree. The loaded
// allowances must govern an actual trigger write, not just agree as maps. This test changes cwd and
// the git environment to keep the production loader inside each temporary repository, so runs alone.
func TestLoadedFunctionBaselinesJudgeAnotherOwnersTrigger(t *testing.T) {
	all := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
		create table messages (id int);
		create table question_owner_revisions (id int);
		create function public.messages_search_items_queue() returns trigger language plpgsql as $$
			begin insert into public.question_owner_revisions values (new.id); return new; end $$;
		create trigger messages_search_items_queue after insert on public.messages for each row
			execute function public.messages_search_items_queue();`})
	records := recordSet(all, map[string]string{versionTable: "platform", "messages": "posts", "question_owner_revisions": "graph"})
	records.FunctionOwners["messages_search_items_queue"] = "search"
	const baseline = "owner function messages_search_items_queue writes=question_owner_revisions\n"
	const refusal = `owner "search" cannot write or alter table "question_owner_revisions", owned by "graph"`
	for _, row := range []struct {
		name       string
		base, head bool
		refusal    string
	}{
		{"a write listed in both versions", true, true, ""},
		{"a head-only allowance", false, true, refusal},
		{"a missing head baseline", true, false, refusal},
		{"no baseline in either version", false, false, refusal},
	} {
		t.Run(row.name, func(t *testing.T) {
			repo := t.TempDir()
			for _, entry := range os.Environ() {
				name, _, _ := strings.Cut(entry, "=")
				if strings.HasPrefix(name, "GIT_") {
					t.Setenv(name, "")
					if err := os.Unsetenv(name); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Setenv("HOME", t.TempDir())
			t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_ALLOW_PROTOCOL", "file")
			t.Chdir(repo)
			name := filepath.Join(repo, filepath.FromSlash(tables.BaselineDir), tables.FunctionBaselineFile)
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			runIsolatedGit(t, repo, "init", "-q")
			if row.base {
				if err := os.WriteFile(name, []byte(baseline), 0o600); err != nil {
					t.Fatal(err)
				}
				runIsolatedGit(t, repo, "add", ".")
			}
			runIsolatedGit(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
			if row.head {
				if err := os.WriteFile(name, []byte(baseline), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if row.base {
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
			}
			functions, err := loadFunctionBaselines(t.Context(), repo, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			added := loadTestMigrations(t, map[string]string{testFile: "-- owner: posts\ninsert into public.messages values (1);"})
			result := checkAddedMigrations(t.Context(), testDir, history, added, records, records, functions, nil)
			if result.err != nil {
				t.Fatalf("the check could not be taken: %v", result.err)
			}
			judgeFile(t, result, row.refusal)
		})
	}
}
