//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

var functionsThatTheKeyFillRuns = map[string]string{
	"artifacts_scope_marks":                  "it returns while id, ref_key, issue and is_primary stay",
	"asks_scope_marks":                       "it returns while id, documents, issue and the anchor stay",
	"backlink_mark_artifacts":                "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_ask_block_refs":           "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_ask_blocks":               "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_block_refs":               "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_comment_block_refs":       "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_comment_blocks":           "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_document_blocks":          "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_links":                    "the marks of the blocks call it with no link",
	"backlink_mark_message_block_refs":       "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_message_blocks":           "it marks what changed in the columns that a link reads, which is nothing",
	"backlink_mark_pending":                  "the marks of the blocks call it with no link",
	"backlink_mark_refs":                     "it marks what changed in the columns that a link reads, which is nothing",
	"check_states_owe_ci_role_holders":       "it owes a check for a holder whose issue, role or session changed, which is none",
	"comment_side_table_watermark":           "it returns while everything but the keys stays",
	"comments_scope_marks":                   "it returns while id, reply, ask, document, issue and the anchor stay",
	"comments_watermark":                     "it returns while everything but the keys stays",
	"delivery_pull_requests_changed":         "it leaves the keys and the claims out of the columns that it compares",
	"delivery_pull_requests_item_claims":     "it settles nothing while the words, the issue and the commit stay",
	"delivery_rank_link_revision":            "it returns while issue, kind and target stay",
	"delivery_run_jobs_changed":              "it leaves the keys out of the columns that it compares",
	"delivery_runs_changed":                  "it leaves the keys out of the columns that it compares",
	"issue_external_links_item_claims":       "it settles nothing while the links stay",
	"issue_facts_changed":                    "it returns while everything but the keys stays",
	"issue_filings_changed":                  "it returns while everything but the keys stays",
	"issues_item_claims":                     "it settles nothing while the key, the parent, the project and the repository stay",
	"item_search_hashes":                     "an index calls it, and it computes a value alone",
	"lock_unfound_item_sources":              "the steps of the claims call it, for the words that name no stored issue",
	"maintain_pull_request_item_claims":      "the triggers of the claims call it with no row",
	"meaning_vectors_embedding_clear_stmt":   "it returns while no vector is cleared",
	"merge_window_notify":                    "it leaves the keys out of the columns that it compares",
	"messages_scope_marks":                   "it returns while id and issue stay",
	"note_search_items_unwritten":            "it writes nothing in a key fill, and moves a sequence on where the rows moved",
	"projects_item_claims":                   "it settles nothing while the default repository stays",
	"pull_request_former_heads_item_heads":   "it writes nothing while the commit stays",
	"pull_request_heads_item_claims":         "it settles nothing while the words, the issue and the commit stay",
	"pull_request_heads_older_read":          "it returns while a head's event and content stay",
	"pull_request_heads_unread_write":        "it returns while a head's event and content stay",
	"pull_request_item_claim_marks_notify":   "it tells the worker of a mark, and the fill leaves none",
	"refresh_issue_pull_request_item_claims": "it returns where it is called with no issue",
	"search_coverage_count_embeddings":       "it stores the change of its counts, which is none",
	"search_coverage_issue_classes":          "it returns while the counted columns stay",
	"search_items_word_counts_after_update":  "it adds the words of rows whose text or own project changed, which are none",
	"search_upkeep_embedding_rows":           "it returns while the text, its hash, the vector and the state stay",
	"search_upkeep_has_switched":             "search_coverage_count_embeddings asks it whether search upkeep has switched, and it writes nothing",
	"search_word_counts_add":                 "search_items_word_counts_after_update calls it with no row",
	"session_titles_writer_source":           "it keeps the writer of a title, for the keys",
}

// TestTheKeyFillRunsNoFunctionThatNobodyJudged: the fill updates every stored row, and each update runs what stands on the
// table. role_holders_mirror took it for a save and cleared the claims of all role holders.
func TestTheKeyFillRunsNoFunctionThatNobodyJudged(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	var unkeyed []string
	for _, name := range catalog.tables {
		if statement := catalog.unkey[name]; statement != "" {
			unkeyed = append(unkeyed, statement)
		}
	}
	if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, append(unkeyed, `delete from public.key_fills`)...)
	}); err != nil {
		t.Fatal(err)
	}
	requireJudgedFunctions(t, functionsRunBy(t, catalog.database, func(counted *Store) error {
		return counted.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills())
	}), functionsThatTheKeyFillRuns)
}
