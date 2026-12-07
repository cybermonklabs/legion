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
// reviewedTriggers entries reviewed, by table and name: each trigger's definition as
// pg_get_triggerdef prints it and the function it runs. reviewedFunctions holds that function as
// pg_proc holds it, and each function it calls whose reads and writes the entry's bound counts
// (reviewedCallees). The census admits a bounded write of either table above its table limit
// beside these triggers by name alone, and reads no trigger's body (pgmigrate's
// unreviewedTriggers), so a migration that changes a trigger, its function or a function it calls
// changes what was reviewed, and this test fails until a person reads the new text and writes it
// here and on that list.
var reviewedTriggerTexts = map[string]reviewedTrigger{
	"graph_nodes.graph_nodes_block_schema_written":        {"CREATE TRIGGER graph_nodes_block_schema_written AFTER INSERT OR UPDATE ON public.graph_nodes FOR EACH ROW WHEN ((new.kind = ANY (ARRAY['supertag'::text, 'attribute'::text]))) EXECUTE FUNCTION block_schema_changed()", "block_schema_changed"},
	"graph_nodes.graph_nodes_block_schema_removed":        {"CREATE TRIGGER graph_nodes_block_schema_removed AFTER DELETE ON public.graph_nodes FOR EACH ROW WHEN ((old.kind = ANY (ARRAY['supertag'::text, 'attribute'::text]))) EXECUTE FUNCTION block_schema_changed()", "block_schema_changed"},
	"graph_nodes.graph_nodes_question_revisions_inserted": {"CREATE TRIGGER graph_nodes_question_revisions_inserted AFTER INSERT ON public.graph_nodes FOR EACH ROW WHEN (((new.visibility = 'author'::text) AND (new.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text])))) EXECUTE FUNCTION graph_nodes_question_revisions()", "graph_nodes_question_revisions"},
	"graph_nodes.graph_nodes_question_revisions_changed":  {"CREATE TRIGGER graph_nodes_question_revisions_changed AFTER UPDATE ON public.graph_nodes FOR EACH ROW WHEN ((((old.visibility IS DISTINCT FROM new.visibility) OR ((old.made_by IS DISTINCT FROM new.made_by) AND ((old.visibility = 'author'::text) OR (new.visibility = 'author'::text)))) AND ((old.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text])) OR (new.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text]))))) EXECUTE FUNCTION graph_nodes_question_revisions()", "graph_nodes_question_revisions"},
	"graph_nodes.graph_nodes_question_revisions_deleted":  {"CREATE TRIGGER graph_nodes_question_revisions_deleted AFTER DELETE ON public.graph_nodes FOR EACH ROW WHEN (((old.visibility = 'author'::text) AND (old.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text])))) EXECUTE FUNCTION graph_nodes_question_revisions()", "graph_nodes_question_revisions"},
	"graph_nodes.backlink_mark_graph_nodes_insert":        {"CREATE TRIGGER backlink_mark_graph_nodes_insert AFTER INSERT ON public.graph_nodes REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_nodes()", "backlink_mark_graph_nodes"},
	"graph_nodes.backlink_mark_graph_nodes_update":        {"CREATE TRIGGER backlink_mark_graph_nodes_update AFTER UPDATE ON public.graph_nodes REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_nodes()", "backlink_mark_graph_nodes"},
	"graph_nodes.backlink_mark_graph_nodes_delete":        {"CREATE TRIGGER backlink_mark_graph_nodes_delete AFTER DELETE ON public.graph_nodes REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_nodes()", "backlink_mark_graph_nodes"},
	"graph_nodes.backlink_mark_graph_nodes_truncate":      {"CREATE TRIGGER backlink_mark_graph_nodes_truncate BEFORE TRUNCATE ON public.graph_nodes FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_truncate()", "backlink_mark_truncate"},
	"graph_tuples.backlink_mark_graph_tuples_insert":      {"CREATE TRIGGER backlink_mark_graph_tuples_insert AFTER INSERT ON public.graph_tuples REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_tuples()", "backlink_mark_graph_tuples"},
	"graph_tuples.backlink_mark_graph_tuples_update":      {"CREATE TRIGGER backlink_mark_graph_tuples_update AFTER UPDATE ON public.graph_tuples REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_tuples()", "backlink_mark_graph_tuples"},
	"graph_tuples.backlink_mark_graph_tuples_delete":      {"CREATE TRIGGER backlink_mark_graph_tuples_delete AFTER DELETE ON public.graph_tuples REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_graph_tuples()", "backlink_mark_graph_tuples"},
	"graph_tuples.backlink_mark_graph_tuples_truncate":    {"CREATE TRIGGER backlink_mark_graph_tuples_truncate BEFORE TRUNCATE ON public.graph_tuples FOR EACH STATEMENT EXECUTE FUNCTION backlink_mark_truncate()", "backlink_mark_truncate"},
}

// presentUnreviewedGraphTuplesTriggers records catalog facts, not census approvals. These three
// triggers run graph_tuples_question_revisions, which can read several document_blocks rows for
// one (node_kind, node_address): document_blocks_node_address is not unique, and raw renames can
// leave several documents at one address. They stay off pgmigrate's reviewed list, so the census
// refuses an above-limit bounded write of graph_tuples while they are enabled.
var presentUnreviewedGraphTuplesTriggers = map[string]string{
	"graph_tuples_question_revisions_inserted": "CREATE TRIGGER graph_tuples_question_revisions_inserted AFTER INSERT ON public.graph_tuples FOR EACH ROW WHEN (((new.kind = 'copied_from'::text) AND (new.to_kind = 'ask'::text))) EXECUTE FUNCTION graph_tuples_question_revisions()",
	"graph_tuples_question_revisions_changed":  "CREATE TRIGGER graph_tuples_question_revisions_changed AFTER UPDATE ON public.graph_tuples FOR EACH ROW WHEN ((((old.kind = 'copied_from'::text) AND (old.to_kind = 'ask'::text)) OR ((new.kind = 'copied_from'::text) AND (new.to_kind = 'ask'::text)))) EXECUTE FUNCTION graph_tuples_question_revisions()",
	"graph_tuples_question_revisions_deleted":  "CREATE TRIGGER graph_tuples_question_revisions_deleted AFTER DELETE ON public.graph_tuples FOR EACH ROW WHEN (((old.kind = 'copied_from'::text) AND (old.to_kind = 'ask'::text))) EXECUTE FUNCTION graph_tuples_question_revisions()",
}

// reviewedFunction is a function a reviewed trigger runs or calls, as pg_proc holds it: its
// arguments as pg_get_function_identity_arguments prints them, its source (prosrc), and the
// settings it runs under (proconfig), none where it sets none.
type reviewedFunction struct {
	arguments, source string
	settings          []string
}

// reviewedFunctions is each function the reviewed triggers run, and each function those call
// (reviewedCallees), by name.
var reviewedFunctions = map[string]reviewedFunction{
	"block_schema_changed":           {source: reviewedBlockSchemaChanged},
	"graph_nodes_question_revisions": {source: reviewedQuestionRevisions},
	"question_document_bump":         {arguments: "bump_artifact_id uuid", source: reviewedQuestionDocumentBump, settings: reviewedBumpSettings},
	"question_owner_bump":            {arguments: "bump_issue_key text, bump_artifact_id uuid", source: reviewedQuestionOwnerBump, settings: reviewedBumpSettings},
	"backlink_mark_graph_nodes":      {source: reviewedBacklinkMarkGraphNodes, settings: reviewedMarkSettings},
	"backlink_mark_graph_tuples":     {source: reviewedBacklinkMarkGraphTuples, settings: reviewedMarkSettings},
	"backlink_mark_truncate":         {source: reviewedBacklinkMarkTruncate},
}

// reviewedCallees is the functions each reviewed trigger's function calls whose reads and writes
// its entry's bound counts. A call names a function and not its body, so each is held to its
// reviewed text as the trigger's own function is, and the store must hold exactly one function of
// each name in all its schemas: another of that name, an overload or one in a schema ahead on a
// writer's search_path, can answer a call the reviewed one was to answer. The backlink mark
// functions call only pg_catalog functions and have no such callee.
var reviewedCallees = map[string][]string{
	"graph_nodes_question_revisions": {"question_document_bump", "question_owner_bump"},
}

// reviewedBumpSettings are the settings each bump runs under, as pg_proc.proconfig holds them, in
// the order of the function's set clauses. A bump's bound of 17 rows is the bound of an ordered
// index scan that stops at its limit, and with sequential or bitmap scans on, a planner can read
// every row of a key, or of the table, for each bump, so a bump without both is not the one
// reviewed.
var reviewedBumpSettings = []string{"enable_seqscan=off", "enable_bitmapscan=off"}

// reviewedMarkSettings are the settings backlink_mark_graph_nodes and backlink_mark_graph_tuples
// run under, as pg_proc.proconfig holds them: each insert uses a generic plan from its first
// execution on a connection and reuses it until Postgres invalidates it.
var reviewedMarkSettings = []string{"plan_cache_mode=force_generic_plan"}

// reviewedBlockSchemaChanged is block_schema_changed's source as 20261109051232_graph_supertags
// created it, the body both of its triggers run: one notification on one channel with no payload,
// which Postgres folds into one per transaction, and no table read.
const reviewedBlockSchemaChanged = "\nbegin\n  perform pg_notify('dispatch_block_schema', '');\n  return null;\nend "

// reviewedBacklinkMarkGraphNodes and reviewedBacklinkMarkGraphTuples are the functions
// 20261207084500_backlink_counts's insert, update and delete triggers run on each table, as
// refs.backlinkMarkFunction writes them: once for each statement, they read that statement's own
// transition rows and no table, one pass for each of the mark's two lists (the issues and the node
// pairs), and insert at most one row into backlink_marks, a table no foreign key reaches from
// these rows, then notify one channel with no payload. An update finds the multiset difference of
// its two sides (`except all`, both ways), by the columns the count reads, to leave out the rows
// the update did not change there, and the two passes read the rows that difference kept. Its
// reads grow with the statement's changed rows, not either table's size.
const reviewedBacklinkMarkGraphNodes = `
begin
  if tg_op = 'INSERT' then
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with moved as ((select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o
        except all select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n)
      union all (select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n
        except all select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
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
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with moved as ((select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o
        except all select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n)
      union all (select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n
        except all select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end `

// reviewedBacklinkMarkTruncate is backlink_mark_truncate's source as 20261207084500_backlink_counts
// created it, which each table's truncate trigger runs: before a truncate alone, which no bounded
// write is, it reads every key of issues and inserts one row into backlink_marks.
const reviewedBacklinkMarkTruncate = `
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  return null;
end `

// reviewedQuestionRevisions is graph_nodes_question_revisions' source as
// 20261203165018_question_map_revisions created it, the body the question map's three graph_nodes
// triggers run, which 20261203165024_question_revisions_graph_nodes_triggers creates.
// For each side of the written node (one, or two where an update of the primary key changes the
// kind or the id) that is an artifact, ask, comment or message node it reads at most one row by a
// unique key (artifacts_ref_key_key by ref_key, or asks_id_text, comments_id_text,
// messages_id_text by id::text) and bumps the question map's revisions for at most four keys of
// it through question_document_bump and question_owner_bump, each of which reads at most
// 17 rows of its key and writes at most 17, and waits on no lock. It writes no other table.
const reviewedQuestionRevisions = `
declare
  kinds text[];
  ids text[];
  side integer;
  held record;
  anchored uuid;
begin
  if tg_op = 'INSERT' then
    kinds := array[new.kind];
    ids := array[new.id];
  elsif tg_op = 'DELETE' then
    kinds := array[old.kind];
    ids := array[old.id];
  elsif old.kind = new.kind and old.id = new.id then
    kinds := array[new.kind];
    ids := array[new.id];
  else
    kinds := array[old.kind, new.kind];
    ids := array[old.id, new.id];
  end if;
  for side in 1 .. array_length(kinds, 1) loop
    if kinds[side] = 'artifact' then
      for held in select a.id from artifacts a where a.ref_key = ids[side] loop
        perform question_document_bump(held.id);
      end loop;
    elsif kinds[side] = 'ask' then
      for held in select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor ->> 'artifact_id' as anchor_artifact from asks k where k.id::text = ids[side] loop
        anchored := case when pg_input_is_valid(held.anchor_artifact, 'uuid') then held.anchor_artifact::uuid end;
        perform question_document_bump(held.block_artifact_id);
        perform question_document_bump(anchored);
        perform question_document_bump(held.artifact_id);
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    elsif kinds[side] = 'comment' then
      for held in select c.issue_key, c.artifact_id from comments c where c.id::text = ids[side] loop
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    elsif kinds[side] = 'message' then
      for held in select m.issue_key from messages m where m.id::text = ids[side] loop
        perform question_owner_bump(held.issue_key, null);
      end loop;
    end if;
  end loop;
  return null;
end `

// reviewedQuestionDocumentBump is question_document_bump's source as
// 20261203165018_question_map_revisions created it: a probe of one entry of the key's
// (artifact_id, xid) index, which ends the call where this transaction has bumped the document
// already, then one statement that takes the key's first 16 rows in index order, locks those it
// can lock without waiting, deletes them and inserts one, so a call reads at most 17 rows and
// writes at most 17.
const reviewedQuestionDocumentBump = `
begin
  if bump_artifact_id is null then
    return;
  end if;
  -- bump:probe
  perform 1 from question_document_revisions r where r.artifact_id = $1 and r.xid = pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from question_document_revisions r where r.artifact_id = $1 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from question_document_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from question_document_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into question_document_revisions (artifact_id, weight)
  select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
  -- end:fold
end `

// reviewedQuestionOwnerBump is question_owner_bump's source as
// 20261203165018_question_map_revisions created it: question_document_bump's probe and fold, on
// the (issue_key, xid) index for an issue or else on the (artifact_id, xid) index for a document
// no issue owns, one of the two for each call.
const reviewedQuestionOwnerBump = `
begin
  if bump_issue_key is not null then
    -- bump:issue-probe
    perform 1 from question_owner_revisions r where r.issue_key = $1 and r.xid = pg_current_xact_id();
    -- end:issue-probe
    if found then
      return;
    end if;
    -- bump:issue-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.issue_key = $1 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (issue_key, weight)
    select $1, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:issue-fold
  elsif bump_artifact_id is not null then
    -- bump:artifact-probe
    perform 1 from question_owner_revisions r where r.artifact_id = $2 and r.xid = pg_current_xact_id();
    -- end:artifact-probe
    if found then
      return;
    end if;
    -- bump:artifact-fold
    with candidates as (
      select r.ctid as tid from question_owner_revisions r where r.artifact_id = $2 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into question_owner_revisions (artifact_id, weight)
    select $2, 1 + coalesce(sum(f.weight), 0) from folded f;
    -- end:artifact-fold
  end if;
end `

// reviewedTriggerTables are the tables pgmigrate's reviewedTriggers names triggers of.
var reviewedTriggerTables = []string{"graph_nodes", "graph_tuples"}

// The triggers on pgmigrate's reviewed list, over a store this tree's runner migrated, are the
// triggers the list's entries reviewed: graph_nodes holds exactly its reviewed triggers (the two
// of the block schema, the three of the question map's revisions, 20261203165024, and the four of
// the backlink count's marks), and graph_tuples holds exactly its reviewed triggers and its three
// recorded unreviewed ones.
// Each reviewed trigger's definition and function are the reviewed text, and that function and
// each function it calls hold the reviewed arguments, source and settings. Each callee is the one
// function of its name. The census still refuses an above-limit bounded write of graph_tuples
// for its unreviewed triggers. The controls change a trigger, a function's body, a callee's body,
// a callee's settings and a callee's name on graph_nodes, and the mark function's body on
// graph_tuples, in the test's own database, as a later migration could, and the same comparison
// must then name them.
func TestTheReviewedTriggersAreTheOnesTheStoreHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	for _, table := range reviewedTriggerTables {
		reviewed := pgmigrate.ReviewedTriggerNames(table)
		if len(reviewed) == 0 {
			t.Fatalf("pgmigrate reviews no trigger of %s, so this test compares nothing", table)
		}
		want := slices.Clone(reviewed)
		if table == "graph_tuples" {
			for name, definition := range presentUnreviewedGraphTuplesTriggers {
				if slices.Contains(reviewed, name) {
					t.Fatalf("%s is present but unreviewed for bounded writes, yet pgmigrate reviews it", name)
				}
				want = append(want, name)
				var held string
				if err := store.Pool.QueryRow(ctx, `
					select pg_get_triggerdef(t.oid) from pg_trigger t
					where t.tgrelid = 'graph_tuples'::regclass and t.tgname = $1`, name).Scan(&held); err != nil {
					t.Fatalf("read the present unreviewed trigger %s: %v", name, err)
				}
				if held != definition {
					t.Fatalf("%s is defined as %q, recorded as %q without a census approval", name, held, definition)
				}
			}
		}
		slices.Sort(want)
		if held := enabledTriggers(t, ctx, store, table); !slices.Equal(want, held) {
			t.Fatalf("%s holds the enabled triggers %q, want exactly %q: the reviewed triggers and the explicitly recorded unreviewed ones", table, held, want)
		}
		if differences := reviewedTriggerDifferences(t, ctx, store, table, reviewed); len(differences) != 0 {
			t.Fatalf("%s's reviewed triggers are not the ones the store holds:\n%s", table, differences)
		}
	}

	// An above-limit write that would otherwise be bounded still refuses graph_tuples for
	// these enabled, unreviewed triggers. The census reads this statement but never applies it.
	migrations := slices.Clone(shippedMigrations(t))
	version := migrations[len(migrations)-1].Version + 1
	migrations = append(migrations, pgmigrate.Migration{
		Version: version,
		Name:    fmt.Sprintf("%014d_unreviewed_graph_tuples.up.sql", version),
		SQL:     "update graph_tuples set asserted = false where seq = 1",
	})
	report := censusOfHandBuiltMigrations(t, store.Pool.Config().ConnString(), migrations, pgmigrate.CensusOptions{TableLimit: 1})
	if len(report.Pending) != 1 {
		t.Fatalf("control: want one pending bounded write of graph_tuples:\n%s", reportText(report))
	}
	entry := report.Pending[0]
	if len(entry.Tables) != 1 || entry.Tables[0].Name != "graph_tuples" || entry.Tables[0].Bytes <= 1 ||
		entry.Tables[0].BoundedWrites != 0 || len(entry.Refusals) != 1 ||
		!strings.Contains(entry.Refusals[0], "and graph_tuples has the enabled triggers ") ||
		!strings.Contains(entry.Refusals[0], "which are not on the census's reviewed list") {
		t.Fatalf("control: want graph_tuples above the one-byte limit refused for its unreviewed triggers:\n%s", reportText(report))
	}
	for name := range presentUnreviewedGraphTuplesTriggers {
		if !strings.Contains(entry.Refusals[0], name) {
			t.Fatalf("control: the census did not name the enabled unreviewed trigger %s:\n%s", name, reportText(report))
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

	// The second control: the function the block schema's two row triggers run, changed as a
	// later migration could change it. The comparison must name the function as well.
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

	// The third control: question_document_bump, which graph_nodes_question_revisions calls, made
	// again under the same settings with a body that sums every row of its key, as a later
	// migration could make it. The question map's triggers and their function stay as reviewed,
	// and the comparison must name the bump's source as well, and not its settings.
	if _, err := store.Pool.Exec(ctx, `create or replace function question_document_bump(bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  insert into question_document_revisions (artifact_id, weight)
  select $1, 1 + coalesce(sum(r.weight), 0) from question_document_revisions r where r.artifact_id = $1;
end $$`); err != nil {
		t.Fatalf("control: change question_document_bump: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, "graph_nodes", nodes); len(differences) != 3 ||
		!slices.ContainsFunc(differences, func(d string) bool { return strings.HasPrefix(d, "question_document_bump: its source is") }) {
		t.Fatalf("control: with question_document_bump summing every row of its key the comparison found %q, want the trigger, the function and the bump's source named", differences)
	}

	// The fourth control: question_owner_bump's source left as it is and one of its settings
	// reset, so that a planner may read its key, or its whole table, by a sequential scan. The
	// comparison must name the bump's settings as well, and not its source.
	if _, err := store.Pool.Exec(ctx, `alter function question_owner_bump(text, uuid) reset enable_seqscan`); err != nil {
		t.Fatalf("control: reset question_owner_bump's enable_seqscan: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, "graph_nodes", nodes); len(differences) != 4 ||
		!slices.ContainsFunc(differences, func(d string) bool { return strings.HasPrefix(d, "question_owner_bump: its settings are") }) {
		t.Fatalf("control: with question_owner_bump's enable_seqscan reset the comparison found %q, want the bump's settings named beside the three before", differences)
	}

	// The fifth control: a second question_owner_bump, beside the reviewed one, whose second
	// argument is text. It answers graph_nodes_question_revisions' call for a message node, whose
	// second argument is an untyped null, in the reviewed one's place, so the comparison must name
	// the two functions of that name.
	if _, err := store.Pool.Exec(ctx, `create function question_owner_bump(bump_issue_key text, bump_artifact_id text) returns void language plpgsql as $$
begin
end $$`); err != nil {
		t.Fatalf("control: create a second question_owner_bump: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, "graph_nodes", nodes); len(differences) != 4 ||
		!slices.ContainsFunc(differences, func(d string) bool {
			return strings.HasPrefix(d, "question_owner_bump: the store holds 2 functions of that name")
		}) {
		t.Fatalf("control: with a second question_owner_bump the comparison found %q, want the two functions of that name named", differences)
	}

	// The sixth control: the function graph_tuples' three mark triggers run, made under the same
	// settings to read the table it marks. The comparison must name the function's source once.
	if _, err := store.Pool.Exec(ctx, `create or replace function backlink_mark_graph_tuples() returns trigger language plpgsql
  set plan_cache_mode = force_generic_plan as $$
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
// function, is not the reviewed text, and each function once, a trigger's or one it calls, whose
// arguments, source or settings are not the reviewed ones, or of whose name, for one it calls,
// the store holds no function or more than one.
func reviewedTriggerDifferences(t *testing.T, ctx context.Context, store *Store, table string, names []string) []string {
	t.Helper()
	var differences []string
	compared := map[string]bool{}
	for _, name := range names {
		want, ok := reviewedTriggerTexts[table+"."+name]
		if !ok {
			differences = append(differences, fmt.Sprintf("%s: pgmigrate reviews it and this test holds no reviewed text for it", name))
			continue
		}
		var definition, function string
		var held reviewedFunction
		if err := store.Pool.QueryRow(ctx, `
			select pg_get_triggerdef(t.oid), p.proname::text, pg_get_function_identity_arguments(p.oid), p.prosrc, p.proconfig
			from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = to_regclass($1) and t.tgname = $2`, table, name).Scan(&definition, &function, &held.arguments, &held.source, &held.settings); err != nil {
			t.Fatalf("read the trigger %s of %s: %v", name, table, err)
		}
		if definition != want.definition {
			differences = append(differences, fmt.Sprintf("%s: defined as %q, reviewed as %q", name, definition, want.definition))
		}
		if function != want.function {
			differences = append(differences, fmt.Sprintf("%s: runs %s, reviewed as running %s", name, function, want.function))
			continue
		}
		if compared[function] {
			continue
		}
		compared[function] = true
		differences = append(differences, functionDifferences(function, held)...)
		for _, callee := range reviewedCallees[function] {
			if compared[callee] {
				continue
			}
			compared[callee] = true
			differences = append(differences, calleeDifferences(t, ctx, store, callee)...)
		}
	}
	return differences
}

// calleeDifferences is each way the function named callee, which a reviewed trigger's function
// calls, is not the reviewed one, or, where the store holds no function of that name or more than
// one in all its schemas, that alone: a call by that name then reaches none, or may reach another.
func calleeDifferences(t *testing.T, ctx context.Context, store *Store, callee string) []string {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `
		select p.oid::regprocedure::text, pg_get_function_identity_arguments(p.oid), p.prosrc, p.proconfig
		from pg_proc p where p.proname = $1 order by 1`, callee)
	if err != nil {
		t.Fatalf("list the functions named %s: %v", callee, err)
	}
	var signatures []string
	var held []reviewedFunction
	for rows.Next() {
		var signature string
		var function reviewedFunction
		if err := rows.Scan(&signature, &function.arguments, &function.source, &function.settings); err != nil {
			t.Fatalf("read a function named %s: %v", callee, err)
		}
		signatures = append(signatures, signature)
		held = append(held, function)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list the functions named %s: %v", callee, err)
	}
	switch len(held) {
	case 1:
		return functionDifferences(callee, held[0])
	case 0:
		return []string{fmt.Sprintf("%s: the store holds no function of that name, reviewed as one", callee)}
	default:
		return []string{fmt.Sprintf("%s: the store holds %d functions of that name (%s), reviewed as one", callee, len(held), strings.Join(signatures, ", "))}
	}
}

// functionDifferences is each way the function named function, as the store holds it (held), is
// not its reviewedFunctions entry: its arguments, its source and its settings.
func functionDifferences(function string, held reviewedFunction) []string {
	reviewed := reviewedFunctions[function]
	var differences []string
	if held.arguments != reviewed.arguments {
		differences = append(differences, fmt.Sprintf("%s: takes (%s), reviewed as taking (%s)", function, held.arguments, reviewed.arguments))
	}
	if held.source != reviewed.source {
		differences = append(differences, fmt.Sprintf("%s: its source is %q, reviewed as %q", function, held.source, reviewed.source))
	}
	if !slices.Equal(held.settings, reviewed.settings) {
		differences = append(differences, fmt.Sprintf("%s: its settings are %q, reviewed as %q", function, held.settings, reviewed.settings))
	}
	return differences
}
