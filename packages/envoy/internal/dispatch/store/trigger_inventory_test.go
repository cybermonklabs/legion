package store

import (
	"context"
	"maps"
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

var searchTriggers = map[string][]string{
	"the near-copy check has to know a title in the moment that the issue is saved, and a worker would write title_lexemes later": {
		"issues.issues_search",
	},
	"queues the item, whose words the search items worker makes after the commit": {
		"artifact_versions.artifact_versions_search_items_queue",
		"artifacts.artifacts_search_items_queue",
		"asks.asks_search_items_queue",
		"comments.comments_search_items_queue",
		"document_search.document_search_items_queue",
		"file_text.file_text_search_items_queue",
		"issues.issues_search_items_queue",
		"messages.messages_search_items_queue",
	},
	"tells the server that wrote the item that the search items worker has work": {
		"search_items_queue.search_items_queue_stamp",
	},
	"a search at a past time reads the words of each document version": {
		"artifact_versions.artifact_versions_document_search",
		"artifact_versions.artifact_versions_search",
	},
	"belongs to the older word counts, and goes with their tables": {
		"document_search.document_search_term_queue",
	},
	"keeps what the ranking by keyword reads in step with each write of search_items": {
		"search_items.search_items_bm25_terms_insert",
		"search_items.search_items_bm25_terms_update",
		"search_items.search_items_unwritten_insert",
		"search_items.search_items_unwritten_update",
		"search_items.search_items_word_counts_delete",
		"search_items.search_items_word_counts_insert",
		"search_items.search_items_word_counts_update",
	},
	"keeps the time at which each text of an item stopped being the current one": {
		"search_text_versions.search_text_versions_end_kept",
		"search_text_versions.search_text_versions_inserted",
	},
	"keeps the copies of the vectors that search by meaning reads in step with the item and its project": {
		"artifact_deletions.meaning_vectors_document_marked",
		"artifact_deletions.meaning_vectors_document_unmarked",
		"artifacts.meaning_vectors_artifact_changed",
		"artifacts.meaning_vectors_artifact_deleted",
		"artifacts.meaning_vectors_artifact_hidden_delete",
		"artifacts.meaning_vectors_artifact_insert",
		"asks.meaning_vectors_ask_changed",
		"asks.meaning_vectors_ask_deleted",
		"asks.meaning_vectors_ask_hidden_delete",
		"asks.meaning_vectors_ask_insert",
		"comments.meaning_vectors_comment_changed",
		"comments.meaning_vectors_comment_deleted",
		"comments.meaning_vectors_comment_hidden",
		"comments.meaning_vectors_comment_hidden_delete",
		"comments.meaning_vectors_comment_insert",
		"embeddings.embeddings_project_key_label",
		"embeddings.meaning_vectors_clear",
		"embeddings.meaning_vectors_delete",
		"embeddings.meaning_vectors_insert",
		"embeddings.meaning_vectors_relabel",
		"embeddings.meaning_vectors_truncate",
		"embeddings.meaning_vectors_update",
		"issues.meaning_vectors_issue_changed",
		"issues.meaning_vectors_issue_deleted",
		"issues.meaning_vectors_issue_hidden_delete",
		"issues.meaning_vectors_issue_insert",
		"meaning_vectors_fill.meaning_vectors_fill_progress",
		"messages.meaning_vectors_message_changed",
		"messages.meaning_vectors_message_deleted",
		"messages.meaning_vectors_message_hidden",
		"messages.meaning_vectors_message_hidden_delete",
		"messages.meaning_vectors_message_insert",
	},
	"queues the item for the repeat pass, which compares its passages after the commit": {
		"embeddings.meaning_vectors_repeat_text_change",
		"meaning_vectors.meaning_vectors_repeat_delete",
		"meaning_vectors.meaning_vectors_repeat_insert",
		"meaning_vectors.meaning_vectors_repeat_update",
	},
	"marks what the write changed, and search upkeep queues and counts it after the commit": {
		"artifact_versions.search_upkeep_artifact_versions_before_truncate",
		"artifact_versions.search_upkeep_artifact_versions_delete",
		"artifact_versions.search_upkeep_artifact_versions_insert",
		"artifact_versions.search_upkeep_artifact_versions_truncate",
		"artifact_versions.search_upkeep_artifact_versions_update",
		"artifacts.search_upkeep_artifacts_delete",
		"artifacts.search_upkeep_artifacts_insert",
		"artifacts.search_upkeep_artifacts_truncate",
		"artifacts.search_upkeep_artifacts_update",
		"check_results.search_upkeep_check_results_delete",
		"check_results.search_upkeep_check_results_insert",
		"check_results.search_upkeep_check_results_truncate",
		"components.search_upkeep_components_delete",
		"components.search_upkeep_components_insert",
		"components.search_upkeep_components_truncate",
		"embedding_queue.search_upkeep_embedding_queue_before_truncate",
		"embedding_queue.search_upkeep_embedding_queue_delete",
		"embedding_queue.search_upkeep_embedding_queue_insert",
		"embedding_queue.search_upkeep_embedding_queue_update",
		"embeddings.search_upkeep_embeddings_delete",
		"embeddings.search_upkeep_embeddings_insert",
		"embeddings.search_upkeep_embeddings_truncate",
		"embeddings.search_upkeep_embeddings_update",
		"handoffs.search_upkeep_handoffs_delete",
		"handoffs.search_upkeep_handoffs_insert",
		"handoffs.search_upkeep_handoffs_truncate",
		"issues.search_upkeep_issues_delete",
		"issues.search_upkeep_issues_insert",
		"issues.search_upkeep_issues_truncate",
		"issues.search_upkeep_issues_update",
	},
	"keeps a post that search reads as a comment, or not at all, from a row of search_items, and makes no words": {
		"search_items.search_items_comment_owner",
		"search_items.search_items_no_message",
	},
	"writes the comment of a message that an earlier build wrote, and owes that comment its windows": {
		"messages.write_comment_of_message",
	},
	"records for good that the database has switched to search upkeep": {
		"search_upkeep_state.search_upkeep_state_switched",
	},
	"keeps who may read the record of a person's search, and makes no words and no vector": {
		"search_opened_hits.dispatch_stamp_search_opened_hit",
		"search_records.dispatch_search_record_changes",
		"search_records.dispatch_stamp_search_record",
	},
}

const searchTriggerCatalog = `
select c.relname || '.' || t.tgname
from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgparentid = 0
  and t.tgname !~ '^zz_row_security_'
  and concat_ws(' ', t.tgname, p.proname, p.prosrc) ~* 'search|embed|lexeme|meaning|vector|bm25'`

func TestEachTriggerThatDoesSearchWorkHasItsReason(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	named := slices.Concat(slices.Collect(maps.Values(searchTriggers))...)
	compareCatalogLists(t, catalogList(t, t.Context(), database, searchTriggerCatalog), named)

	changeRow(t, database, `create function public.count_title() returns trigger language plpgsql as $$
		begin
		  perform public.search_vector('', new.title);
		  return new;
		end $$`)
	changeRow(t, database, `create trigger count_title before insert on public.issues for each row execute function public.count_title()`)
	added := catalogDifference(catalogList(t, t.Context(), database, searchTriggerCatalog), named)
	if want := []string{"issues.count_title"}; !slices.Equal(added, want) {
		t.Errorf("control: with one more trigger that makes search words the list lacks %q, want %q", added, want)
	}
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
