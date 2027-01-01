package store

var rowSecurityClosedLater = map[string]string{
	"access_losses":                  "a write that takes a project from a person, or limits them, leaves a note of it there",
	"applied_deliveries":             "the results of an issue read there whether GitHub's deliveries arrive, and which receipts of CI are still owed",
	"artifact_version_pass_owed":     "the delete of an untouched document takes its entry away there",
	"backlink_counts":                "a question's page and the lists of questions read their counts of references there",
	"backlink_pending":               "a write of an item leaves a change for the counts of references there, and a read of those counts takes it",
	"check_state_pull_scope_owed":    "a task's view says whether the checks of its issue are to be read again",
	"check_states_owed":              "saving a plan and accepting a run's report owe the check states of their issue there, through check_states_owe",
	"ci_event_held":                  "the results of an issue read there which receipts of CI are still owed",
	"ci_lane_covers":                 "a request that reads or records results of CI uses it",
	"ci_lane_head_holds":             "a request that reads or records results of CI uses it",
	"ci_receipt_debts":               "a request that reads or records results of CI uses it",
	"delivery_session_group_members": "the page of deliveries reads the sessions of each group there",
	"delivery_session_groups":        "the page of deliveries reads the names of the groups there",
	"doc_compaction_owed":            "every edit of a document owes a compaction there",
	"doc_settlements_pending":        "every edit of a document owes a settlement there",
	"duty_holds":                     "the command bar holds the person's short card there",
	"embedding_queue":                "each save of a text queues its embedding there",
	"event_recipients":               "each write of an event stores its recipients there, and the answers of an agent read them. Under the policies a write finds no follower and no author whose row its writer may not read, and says nothing of it, so first let it find them as the owner (events/static_recipients.go)",
	"going_run_grants":               "a run of the command bar is recorded there",
	"meaning_vectors":                "the search by meaning reads it. With the table closed, dispatch_meaning_owners_queued still confirms a guessed key of an item that waits for a repair",
	"meaning_vectors_default":        "the search by meaning reads it",
	"meaning_vectors_fill":           "the search by meaning reads it",
	"merge_bot_first_readiness":      "the page of a pull request's first readiness reads it there",
	"merge_bot_groups":               "the merge bot's pages read the batches there",
	"merge_bot_queue_reads":          "the merge bot's pages read what stood in the queue there",
	"reference_excerpt_backoff":      "a document's removal forgets its excerpts there",
	"request_invocation_steps":       "a command claims the keys of its steps there",
	"request_invocations":            "a command claims its id there",
	"request_key_steps":              "a write with an Idempotency-Key records its steps there",
	"request_keys":                   "a write with an Idempotency-Key claims its key and keeps its answer there",
	"search_coverage_counts":         "the search's coverage report reads it",
	"search_coverage_deltas":         "the search's coverage report reads it",
	"search_items":                   "the keyword search reads it",
	"search_items_bm25_terms":        "the keyword search reads it",
	"search_items_queue":             "the check for near copies reads there which items the search index still owes a read",
	"search_items_unwritten":         "the keyword search reads it",
	"search_term_queue":              "a document's removal queues its words there",
	"search_term_stats":              "the check for related items reads it",
	"search_term_totals":             "the check for related items reads it",
	"search_upkeep_counts":           "the search's coverage report reads it",
	"search_upkeep_issues":           "the search's coverage report reads it",
	"search_upkeep_mark_texts":       "each delete or change of a document version keeps its former text there",
	"search_upkeep_marks":            "each save of a title or a text marks its change there",
	"search_upkeep_state":            "each save of a title or a text asks there whether to mark its change",
	"search_upkeep_window_ages":      "each save of a text that has a vector takes the vector's age out there",
	"search_word_counts":             "a request may still delete from search_items, and the trigger there takes the words off",
	"search_word_projects":           "a request may still delete from search_items, and the trigger there takes the words off",
	"text_trees":                     "the pages that show a text read its parsed tree there",
	"text_trees_legacy":              "the pages that show a text read its parsed tree there",
	"writing_check_events":           "the check of a rewritten question is recorded there",
}

func init() {
	for name, use := range rowSecurityClosedLater {
		table := RowSecurityClasses[name]
		table.ClosedLater = use
		RowSecurityClasses[name] = table
	}
}
