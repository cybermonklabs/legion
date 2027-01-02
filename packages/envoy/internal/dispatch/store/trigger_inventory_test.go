package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var droppedObjects = []string{
	"function embeddings_enqueue_issue()",
	"function embeddings_enqueue_issue_spec()",
	"function embeddings_enqueue(text, text, text)",
	"function embeddings_enqueue_window(text, text, text, text[])",
	"function search_coverage_issue_refresh(text)",
	"function search_coverage_issue_inputs(text, timestamp with time zone, text, xid)",
	"function search_coverage_issues_refresh()",
	"function search_coverage_artifacts_refresh()",
	"function search_coverage_artifact_versions_refresh()",
	"function search_coverage_count_rows()",
	"function search_coverage_count_embeddings()",
	"function search_coverage_truncated()",
	"function search_coverage_issue_classes()",
	"function search_upkeep_off()",
	"function search_coverage_issues_row_security_stamp()",
	"trigger search_coverage_issues.zz_row_security_stamp",
	"trigger issues.issues_embeddings_enqueue",
	"trigger artifact_versions.artifact_versions_issue_embeddings_enqueue",
	"trigger issues.search_coverage_issues_rows",
	"trigger artifacts.search_coverage_artifacts_rows",
	"trigger artifact_versions.search_coverage_artifact_versions_rows",
	"trigger search_coverage_issues.search_coverage_issue_classes",
	"trigger server_processes.server_processes_search_upkeep_off",
	"trigger issues.search_coverage_issues_truncate",
	"trigger artifacts.search_coverage_artifacts_truncate",
	"trigger artifact_versions.search_coverage_artifact_versions_truncate",
	"trigger embeddings.search_coverage_embeddings_truncate",
	"trigger components.search_coverage_components_truncate",
	"trigger check_results.search_coverage_check_results_truncate",
	"trigger handoffs.search_coverage_handoffs_truncate",
	"trigger artifact_versions.search_coverage_artifact_versions_insert",
	"trigger components.search_coverage_components_insert",
	"trigger check_results.search_coverage_check_results_insert",
	"trigger handoffs.search_coverage_handoffs_insert",
	"trigger artifact_versions.search_coverage_artifact_versions_delete",
	"trigger components.search_coverage_components_delete",
	"trigger check_results.search_coverage_check_results_delete",
	"trigger handoffs.search_coverage_handoffs_delete",
	"trigger embeddings.search_coverage_embeddings_insert",
	"trigger embeddings.search_coverage_embeddings_update",
	"trigger embeddings.search_coverage_embeddings_delete",
	"trigger search_coverage_issues.zz_row_security_stamp_unfilled",
	"function embedding_issue_sources_row_security_stamp()",
	"trigger embedding_issue_sources.zz_row_security_stamp",
	"trigger embedding_issue_sources.zz_row_security_stamp_unfilled",
	"relation search_coverage_counts",
	"relation search_coverage_deltas",
	"relation search_coverage_issues",
	"relation embedding_issue_sources",
	"column embeddings.next_attempt_at",
	"column embeddings.attempt_count",
	"column embeddings.confirmed_failures",
	"column embeddings.dead",
	"column embeddings.dead_model",
	"relation embeddings_pending",
	"relation embeddings_window_unembedded_since",
	"relation embeddings_window_embedded_since",
	"relation embeddings_dead_model",
	"relation search_upkeep_enqueues",
}

const contractCatalog = `
with kept_tables(oid) as (
  select oid from pg_class where relnamespace = 'public'::regnamespace
    and relname in ('search_coverage_counts', 'search_coverage_deltas', 'search_coverage_issues', 'embedding_issue_sources',
      'search_upkeep_enqueues')
)
select 'trigger ' || c.relname || '.' || t.tgname
from pg_trigger t join pg_class c on c.oid = t.tgrelid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
union all
select 'function ' || proname || '(' || oidvectortypes(proargtypes) || ')'
from pg_proc where pronamespace = 'public'::regnamespace
union all
select 'relation ' || c.relname from pg_class c
where c.relnamespace = 'public'::regnamespace
  and not exists (select from pg_index i join kept_tables k on k.oid = i.indrelid where i.indexrelid = c.oid)
  and not exists (select from pg_depend d join kept_tables k on k.oid = d.refobjid
                  where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype in ('a', 'i') and c.relkind = 'S')
union all
select 'column ' || c.relname || '.' || a.attname from pg_attribute a join pg_class c on c.oid = a.attrelid
where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f') and a.attnum > 0
  and not a.attisdropped and c.oid not in (select oid from kept_tables)
union all
select 'constraint ' || coalesce(c.relname || '.', '') || k.conname
from pg_constraint k left join pg_class c on c.oid = k.conrelid
where k.connamespace = 'public'::regnamespace and k.conrelid not in (select oid from kept_tables)
  -- PostgreSQL 18 exposes NOT NULL as a constraint. Like a default, it belongs to its column.
  and not exists (
    select from pg_attribute a where c.relname = 'embeddings' and k.contype = 'n'
      and a.attrelid = c.oid and k.conkey = array[a.attnum]
      and a.attname in ('next_attempt_at', 'attempt_count', 'confirmed_failures', 'dead', 'dead_model')
  )
union all
select 'type ' || typname from pg_type
where typnamespace = 'public'::regnamespace and typtype in ('d', 'e', 'r', 'm')`

func TestTheFilesDropTheOlderUpkeepsListAndNothingElse(t *testing.T) {
	t.Parallel()
	store := openStoreWithTheOlderUpkeep(t)
	before := catalogList(t, t.Context(), store, contractCatalog)
	if err := store.migrate(t.Context(), migrationsThrough(t, olderUpkeepGoneMigration)); err != nil {
		t.Fatalf("migrate to %d: %v", olderUpkeepGoneMigration, err)
	}
	after := catalogList(t, t.Context(), store, contractCatalog)
	compareCatalogLists(t, catalogDifference(before, after), droppedObjects)
	compareCatalogLists(t, catalogDifference(after, before), nil)
}

func TestTheRefusalLooksForEachTableColumnAndFunctionThatGoes(t *testing.T) {
	t.Parallel()
	var looksFor []string
	for prefix, names := range map[string][]string{"relation ": olderUpkeepTables, "column embeddings.": olderUpkeepColumns, "function ": olderUpkeepFunctions} {
		for _, name := range names {
			looksFor = append(looksFor, prefix+name)
		}
	}
	var goes []string
	for _, object := range droppedObjects {
		name, _, _ := strings.Cut(object, "(")
		if !strings.HasPrefix(name, "trigger ") && !strings.HasPrefix(name, "relation embeddings_") && name != "relation search_upkeep_enqueues" {
			goes = append(goes, name)
		}
	}
	compareCatalogLists(t, looksFor, goes)
}

func catalogList(t *testing.T, ctx context.Context, db *Store, query string) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func catalogDifference(left, right []string) []string {
	present := make(map[string]bool, len(right))
	for _, item := range right {
		present[item] = true
	}
	var difference []string
	for _, item := range left {
		if !present[item] {
			difference = append(difference, item)
		}
	}
	slices.Sort(difference)
	return difference
}

func compareCatalogLists(t *testing.T, got, want []string) {
	t.Helper()
	if extra := catalogDifference(got, want); len(extra) != 0 {
		t.Errorf("unexpected catalog entries: %q", extra)
	}
	if missing := catalogDifference(want, got); len(missing) != 0 {
		t.Errorf("missing catalog entries: %q", missing)
	}
}
