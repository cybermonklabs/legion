package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// reviewedGraphNodesTriggers are graph_nodes' triggers as pgmigrate's reviewedTriggers entries
// reviewed them: each trigger's definition as pg_get_triggerdef prints it, the function it runs
// (reviewedGraphNodesFunctions), and the source of that function as pg_proc.prosrc holds it
// (reviewedFunctionSources). The census admits a bounded write of graph_nodes above its table
// limit beside these triggers by name alone, and reads no trigger's body (pgmigrate's
// unreviewedTriggers), so a migration that changes a trigger or its function changes what was
// reviewed, and this test fails until a person reads the new text and writes it here and on that
// list.
var reviewedGraphNodesTriggers = map[string]string{
	"graph_nodes_block_schema_written":        "CREATE TRIGGER graph_nodes_block_schema_written AFTER INSERT OR UPDATE ON public.graph_nodes FOR EACH ROW WHEN ((new.kind = ANY (ARRAY['supertag'::text, 'attribute'::text]))) EXECUTE FUNCTION block_schema_changed()",
	"graph_nodes_block_schema_removed":        "CREATE TRIGGER graph_nodes_block_schema_removed AFTER DELETE ON public.graph_nodes FOR EACH ROW WHEN ((old.kind = ANY (ARRAY['supertag'::text, 'attribute'::text]))) EXECUTE FUNCTION block_schema_changed()",
	"graph_nodes_question_revisions_inserted": "CREATE TRIGGER graph_nodes_question_revisions_inserted AFTER INSERT ON public.graph_nodes FOR EACH ROW WHEN (((new.visibility = 'author'::text) AND (new.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text])))) EXECUTE FUNCTION graph_nodes_question_revisions()",
	"graph_nodes_question_revisions_changed":  "CREATE TRIGGER graph_nodes_question_revisions_changed AFTER UPDATE ON public.graph_nodes FOR EACH ROW WHEN ((((old.visibility IS DISTINCT FROM new.visibility) OR ((old.made_by IS DISTINCT FROM new.made_by) AND ((old.visibility = 'author'::text) OR (new.visibility = 'author'::text)))) AND ((old.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text])) OR (new.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text]))))) EXECUTE FUNCTION graph_nodes_question_revisions()",
	"graph_nodes_question_revisions_deleted":  "CREATE TRIGGER graph_nodes_question_revisions_deleted AFTER DELETE ON public.graph_nodes FOR EACH ROW WHEN (((old.visibility = 'author'::text) AND (old.kind = ANY (ARRAY['artifact'::text, 'ask'::text, 'comment'::text, 'message'::text])))) EXECUTE FUNCTION graph_nodes_question_revisions()",
}

// reviewedGraphNodesFunctions is the function each reviewed trigger runs.
var reviewedGraphNodesFunctions = map[string]string{
	"graph_nodes_block_schema_written":        "block_schema_changed",
	"graph_nodes_block_schema_removed":        "block_schema_changed",
	"graph_nodes_question_revisions_inserted": "graph_nodes_question_revisions",
	"graph_nodes_question_revisions_changed":  "graph_nodes_question_revisions",
	"graph_nodes_question_revisions_deleted":  "graph_nodes_question_revisions",
}

// reviewedFunctionSources is the source of each function the reviewed triggers run, as pg_proc.prosrc
// holds it.
var reviewedFunctionSources = map[string]string{
	"block_schema_changed":           reviewedBlockSchemaChanged,
	"graph_nodes_question_revisions": reviewedQuestionRevisions,
}

// reviewedBlockSchemaChanged is block_schema_changed's source as 20261109051232_graph_supertags
// created it, the body both of its triggers run: one notification on one channel with no payload,
// which Postgres folds into one per transaction, and no table read.
const reviewedBlockSchemaChanged = "\nbegin\n  perform pg_notify('dispatch_block_schema', '');\n  return null;\nend "

// reviewedQuestionRevisions is graph_nodes_question_revisions' source as
// 20261203165018_question_map_revisions created it, the body the question map's three triggers run.
// For each side of the written node (one, or two where an update of the primary key changes the
// kind or the id) that is an artifact, ask, comment or message node it reads at most one row by a
// unique key (artifacts_ref_key_key by ref_key, or asks_id_text, comments_id_text,
// messages_id_text by id::text) and calls the four bumps of the question map's revisions for at
// most four keys of it: question_document_bump and question_owner_bump, each of which reads at most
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

// The graph_nodes triggers on pgmigrate's reviewed list (the two of the block schema and the three
// of the question map's revisions), over a store this tree's runner migrated, are the triggers the
// list's entries reviewed: the list names exactly the enabled triggers graph_nodes holds, and each
// one's definition, function and function's source are the reviewed text. The controls change a
// trigger and a function's body in the test's own database, as a later migration could, and the
// same comparison must then name them.
func TestTheReviewedTriggersAreTheOnesTheStoreHolds(t *testing.T) {
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	reviewed := pgmigrate.ReviewedTriggerNames("graph_nodes")
	if len(reviewed) == 0 {
		t.Fatal("pgmigrate reviews no trigger of graph_nodes, so this test compares nothing")
	}
	var held []string
	rows, err := store.Pool.Query(ctx, `
		select t.tgname::text from pg_trigger t
		where t.tgrelid = 'graph_nodes'::regclass and not t.tgisinternal and t.tgenabled <> 'D'
		order by t.tgname`)
	if err != nil {
		t.Fatalf("list graph_nodes' triggers: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("read a trigger's name: %v", err)
		}
		held = append(held, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list graph_nodes' triggers: %v", err)
	}
	if !slices.Equal(slices.Sorted(slices.Values(reviewed)), held) {
		t.Fatalf("graph_nodes holds the enabled triggers %q and pgmigrate reviews %q: each must be reviewed, and reviewed as the store holds it", held, reviewed)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, reviewed); len(differences) != 0 {
		t.Fatalf("graph_nodes' reviewed triggers are not the ones the store holds:\n%s", differences)
	}

	// The first control: one trigger made again without its when clause, so it runs for every
	// node of the store, as a later migration could make it. The comparison must name it alone.
	if _, err := store.Pool.Exec(ctx, `drop trigger graph_nodes_block_schema_removed on graph_nodes;
		create trigger graph_nodes_block_schema_removed after delete on graph_nodes
		for each row execute function block_schema_changed()`); err != nil {
		t.Fatalf("control: make graph_nodes_block_schema_removed again: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, reviewed); len(differences) != 1 || !strings.HasPrefix(differences[0], "graph_nodes_block_schema_removed: defined as") {
		t.Fatalf("control: with graph_nodes_block_schema_removed made without its when clause the comparison found %q, want that trigger named alone", differences)
	}

	// The second control: the function both triggers run, changed as a later migration could
	// change it. The comparison must name the function as well.
	if _, err := store.Pool.Exec(ctx, `create or replace function block_schema_changed() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_block_schema', (select count(*)::text from graph_tuples));
  return null;
end $$`); err != nil {
		t.Fatalf("control: change block_schema_changed: %v", err)
	}
	if differences := reviewedTriggerDifferences(t, ctx, store, reviewed); len(differences) != 2 ||
		!slices.ContainsFunc(differences, func(d string) bool { return strings.HasPrefix(d, "block_schema_changed: its source is") }) {
		t.Fatalf("control: with block_schema_changed reading graph_tuples the comparison found %q, want the trigger and the function named", differences)
	}
}

// reviewedTriggerDifferences is each of the reviewed triggers whose definition, or whose
// function, or whose function's source, is not the reviewed text, and each function once where
// its source differs.
func reviewedTriggerDifferences(t *testing.T, ctx context.Context, store *Store, names []string) []string {
	t.Helper()
	var differences []string
	functions := map[string]bool{}
	for _, name := range names {
		want, ok := reviewedGraphNodesTriggers[name]
		if !ok {
			differences = append(differences, fmt.Sprintf("%s: pgmigrate reviews it and this test holds no reviewed text for it", name))
			continue
		}
		var definition, function, source string
		if err := store.Pool.QueryRow(ctx, `
			select pg_get_triggerdef(t.oid), p.proname::text, p.prosrc from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = 'graph_nodes'::regclass and t.tgname = $1`, name).Scan(&definition, &function, &source); err != nil {
			t.Fatalf("read the trigger %s: %v", name, err)
		}
		if definition != want {
			differences = append(differences, fmt.Sprintf("%s: defined as %q, reviewed as %q", name, definition, want))
		}
		reviewedFunction := reviewedGraphNodesFunctions[name]
		if function != reviewedFunction {
			differences = append(differences, fmt.Sprintf("%s: runs %s, reviewed as running %s", name, function, reviewedFunction))
			continue
		}
		if reviewedSource := reviewedFunctionSources[function]; source != reviewedSource && !functions[function] {
			functions[function] = true
			differences = append(differences, fmt.Sprintf("%s: its source is %q, reviewed as %q", function, source, reviewedSource))
		}
	}
	return differences
}
