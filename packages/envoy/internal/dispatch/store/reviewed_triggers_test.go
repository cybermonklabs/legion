package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// reviewedTrigger is one trigger as pgmigrate's reviewedTriggers entry reviewed it: its definition
// as pg_get_triggerdef prints it, and the function it runs.
type reviewedTrigger struct {
	definition, function string
}

// reviewedTriggerTexts are the triggers of graph_nodes and graph_tuples that pgmigrate's
// reviewedTriggers entries reviewed, by table and name, and reviewedFunctionSources the source of
// each function they run as pg_proc.prosrc holds it. The census admits a bounded write of either
// table above its table limit beside these triggers by name alone, and reads no trigger's body
// (pgmigrate's unreviewedTriggers), so a migration that changes a trigger or its function changes
// what was reviewed, and this test fails until a person reads the new text and writes it here and
// on that list.
var reviewedTriggerTexts = map[string]reviewedTrigger{
	"graph_nodes.graph_nodes_block_schema_written":     {"CREATE TRIGGER graph_nodes_block_schema_written AFTER INSERT OR UPDATE ON public.graph_nodes FOR EACH ROW WHEN ((new.kind = ANY (ARRAY['supertag'::text, 'attribute'::text]))) EXECUTE FUNCTION block_schema_changed()", "block_schema_changed"},
	"graph_nodes.graph_nodes_block_schema_removed":     {"CREATE TRIGGER graph_nodes_block_schema_removed AFTER DELETE ON public.graph_nodes FOR EACH ROW WHEN ((old.kind = ANY (ARRAY['supertag'::text, 'attribute'::text]))) EXECUTE FUNCTION block_schema_changed()", "block_schema_changed"},
	"graph_nodes.backlink_mark_graph_nodes_insert":     {"CREATE TRIGGER backlink_mark_graph_nodes_insert AFTER INSERT ON public.graph_nodes REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_nodes()", "backlink_mark_graph_nodes"},
	"graph_nodes.backlink_mark_graph_nodes_update":     {"CREATE TRIGGER backlink_mark_graph_nodes_update AFTER UPDATE ON public.graph_nodes REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_nodes()", "backlink_mark_graph_nodes"},
	"graph_nodes.backlink_mark_graph_nodes_delete":     {"CREATE TRIGGER backlink_mark_graph_nodes_delete AFTER DELETE ON public.graph_nodes REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_nodes()", "backlink_mark_graph_nodes"},
	"graph_nodes.backlink_mark_graph_nodes_truncate":   {"CREATE TRIGGER backlink_mark_graph_nodes_truncate BEFORE TRUNCATE ON public.graph_nodes FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_truncate()", "backlink_mark_truncate"},
	"graph_tuples.backlink_mark_graph_tuples_insert":   {"CREATE TRIGGER backlink_mark_graph_tuples_insert AFTER INSERT ON public.graph_tuples REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_tuples()", "backlink_mark_graph_tuples"},
	"graph_tuples.backlink_mark_graph_tuples_update":   {"CREATE TRIGGER backlink_mark_graph_tuples_update AFTER UPDATE ON public.graph_tuples REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_tuples()", "backlink_mark_graph_tuples"},
	"graph_tuples.backlink_mark_graph_tuples_delete":   {"CREATE TRIGGER backlink_mark_graph_tuples_delete AFTER DELETE ON public.graph_tuples REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_tuples()", "backlink_mark_graph_tuples"},
	"graph_tuples.backlink_mark_graph_tuples_truncate": {"CREATE TRIGGER backlink_mark_graph_tuples_truncate BEFORE TRUNCATE ON public.graph_tuples FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_truncate()", "backlink_mark_truncate"},
}

// reviewedFunctionSources is the source of each function the reviewed triggers run, by name.
var reviewedFunctionSources = map[string]string{
	"block_schema_changed":       reviewedBlockSchemaChanged,
	"backlink_mark_graph_nodes":  reviewedBacklinkMarkGraphNodes,
	"backlink_mark_graph_tuples": reviewedBacklinkMarkGraphTuples,
	"backlink_mark_truncate":     reviewedBacklinkMarkTruncate,
}

// reviewedBlockSchemaChanged is block_schema_changed's source as 20261109051232_graph_supertags
// created it, the body graph_nodes' two row triggers run: one notification on one channel with no
// payload, which Postgres folds into one per transaction, and no table read.
const reviewedBlockSchemaChanged = "\nbegin\n  perform pg_notify('dispatch_block_schema', '');\n  return null;\nend "

// reviewedBacklinkMarkGraphNodes and reviewedBacklinkMarkGraphTuples are the functions
// 20261201201940_backlink_counts's insert, update and delete triggers run on each table, as
// refs.backlinkMarkFunction writes them: once for each statement, they read that statement's own
// transition rows and no table, and insert at most one row into backlink_marks, a table no
// foreign key reaches from these rows, then notify one channel with no payload. An update's rows
// are sorted once, by the columns the count reads, to leave out the rows the update did not
// change there. So a bounded write's trigger costs a pass over, or a sort of, the rows it wrote.
const reviewedBacklinkMarkGraphNodes = `
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.kind = 'issue' then r.id end, null, null),
        (null, r.kind, r.id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.attributes, s.id, s.kind, s.made_by, s.state, s.visibility
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.attributes, w.id, w.kind, w.made_by, w.state, w.visibility) as moved
              from (select 1 as side, o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o
                    union all select -1 as side, n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.kind = 'issue' then r.id end, null, null),
        (null, r.kind, r.id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.kind = 'issue' then r.id end, null, null),
        (null, r.kind, r.id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end `

// reviewedBacklinkMarkGraphTuples is graph_tuples' function, which reviewedBacklinkMarkGraphNodes
// describes too.
const reviewedBacklinkMarkGraphTuples = `
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.asserted, s.from_id, s.from_kind, s.kind, s.seq, s.to_id, s.to_kind
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.asserted, w.from_id, w.from_kind, w.kind, w.seq, w.to_id, w.to_kind) as moved
              from (select 1 as side, o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o
                    union all select -1 as side, n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end `

// reviewedBacklinkMarkTruncate is backlink_mark_truncate's source as 20261201201940_backlink_counts
// created it, which each table's truncate trigger runs: before a truncate alone, which no bounded
// write is, it reads every key of issues and inserts one row into backlink_marks.
const reviewedBacklinkMarkTruncate = `
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  return null;
end `

// reviewedTriggerTables are the tables pgmigrate's reviewedTriggers names triggers of.
var reviewedTriggerTables = []string{"graph_nodes", "graph_tuples"}

// The triggers on pgmigrate's reviewed list, over a store this tree's runner migrated, are the
// triggers the list's entries reviewed: for each table the list names, it names exactly the
// enabled triggers the table holds, and each one's definition and its function's source are the
// reviewed text. The controls change, in the test's own database, as a later migration could, one
// trigger, the function graph_nodes' row triggers run, and the function graph_tuples' mark
// triggers run, and the same comparison must then name each.
func TestTheReviewedTriggersAreTheOnesTheStoreHolds(t *testing.T) {
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, table := range reviewedTriggerTables {
		reviewed := pgmigrate.ReviewedTriggerNames(table)
		if len(reviewed) == 0 {
			t.Fatalf("pgmigrate reviews no trigger of %s, so this test compares nothing", table)
		}
		if held := enabledTriggers(t, ctx, store, table); !slices.Equal(slices.Sorted(slices.Values(reviewed)), held) {
			t.Fatalf("%s holds the enabled triggers %q and pgmigrate reviews %q: each must be reviewed, and reviewed as the store holds it", table, held, reviewed)
		}
		if differences := reviewedTriggerDifferences(t, ctx, store, table, reviewed); len(differences) != 0 {
			t.Fatalf("%s's reviewed triggers are not the ones the store holds:\n%s", table, differences)
		}
	}

	// The first control: one trigger made again without its when clause, so it runs for every
	// node of the store, as a later migration could make it. The comparison must name it alone.
	nodes := pgmigrate.ReviewedTriggerNames("graph_nodes")
	if _, err := store.Pool.Exec(ctx, `drop trigger graph_nodes_block_schema_removed on graph_nodes;
		create trigger graph_nodes_block_schema_removed after delete on graph_nodes
		for each row execute function block_schema_changed()`); err != nil {
		t.Fatalf("control: make graph_nodes_block_schema_removed again: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, "graph_nodes", nodes); len(differences) != 1 || !strings.HasPrefix(differences[0], "graph_nodes_block_schema_removed: defined as") {
		t.Fatalf("control: with graph_nodes_block_schema_removed made without its when clause the comparison found %q, want that trigger named alone", differences)
	}

	// The second control: the function both row triggers run, changed as a later migration could
	// change it. The comparison must name the function as well.
	if _, err := store.Pool.Exec(ctx, `create or replace function block_schema_changed() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_block_schema', (select count(*)::text from graph_tuples));
  return null;
end $$`); err != nil {
		t.Fatalf("control: change block_schema_changed: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, "graph_nodes", nodes); len(differences) != 2 ||
		!slices.ContainsFunc(differences, func(d string) bool { return strings.HasPrefix(d, "block_schema_changed: its source is") }) {
		t.Fatalf("control: with block_schema_changed reading graph_tuples the comparison found %q, want the trigger and the function named", differences)
	}

	// The third control: the function graph_tuples' three mark triggers run, made to read the
	// table it marks. The comparison must name the function once.
	if _, err := store.Pool.Exec(ctx, `create or replace function backlink_mark_graph_tuples() returns trigger language plpgsql as $$
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  select tg_table_name, 'every', array(select distinct t.to_id from public.graph_tuples t), '[]';
  return null;
end $$`); err != nil {
		t.Fatalf("control: change backlink_mark_graph_tuples: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, "graph_tuples", pgmigrate.ReviewedTriggerNames("graph_tuples")); len(differences) != 1 ||
		!strings.HasPrefix(differences[0], "backlink_mark_graph_tuples: its source is") {
		t.Fatalf("control: with backlink_mark_graph_tuples reading graph_tuples the comparison found %q, want the function named alone", differences)
	}
}

// enabledTriggers is the names of table's enabled triggers, sorted, but those a foreign key makes.
func enabledTriggers(t *testing.T, ctx context.Context, store *Store, table string) []string {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `
		select t.tgname::text from pg_trigger t
		where t.tgrelid = to_regclass($1) and not t.tgisinternal and t.tgenabled <> 'D'
		order by t.tgname`, table)
	if err != nil {
		t.Fatalf("list %s's triggers: %v", table, err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("read a trigger's name: %v", err)
		}
		held = append(held, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list %s's triggers: %v", table, err)
	}
	return held
}

// reviewedTriggerDifferences is each of table's reviewed triggers whose definition, or whose
// function's source, is not the reviewed text, and each function once where its source differs.
func reviewedTriggerDifferences(t *testing.T, ctx context.Context, store *Store, table string, names []string) []string {
	t.Helper()
	var differences []string
	functions := map[string]bool{}
	for _, name := range names {
		want, ok := reviewedTriggerTexts[table+"."+name]
		if !ok {
			differences = append(differences, fmt.Sprintf("%s: pgmigrate reviews it and this test holds no reviewed text for it", name))
			continue
		}
		var definition, function, source string
		if err := store.Pool.QueryRow(ctx, `
			select pg_get_triggerdef(t.oid), p.proname::text, p.prosrc from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = to_regclass($1) and t.tgname = $2`, table, name).Scan(&definition, &function, &source); err != nil {
			t.Fatalf("read the trigger %s of %s: %v", name, table, err)
		}
		if definition != want.definition {
			differences = append(differences, fmt.Sprintf("%s: defined as %q, reviewed as %q", name, definition, want.definition))
		}
		if function != want.function {
			differences = append(differences, fmt.Sprintf("%s: runs %s, reviewed as running %s", name, function, want.function))
			continue
		}
		if reviewed := reviewedFunctionSources[function]; source != reviewed && !functions[function] {
			functions[function] = true
			differences = append(differences, fmt.Sprintf("%s: its source is %q, reviewed as %q", function, source, reviewed))
		}
	}
	return differences
}
