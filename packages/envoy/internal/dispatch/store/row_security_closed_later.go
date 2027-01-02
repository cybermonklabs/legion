package store

var rowSecurityClosedLater = map[string]string{
	"access_losses":               "a write that takes a project from a person, or limits them, leaves a note of it there",
	"artifact_version_pass_owed":  "the delete of an untouched document takes its entry away there",
	"doc_compaction_owed":         "every edit of a document owes a compaction there",
	"doc_settlements_pending":     "every edit of a document owes a settlement there",
	"duty_holds":                  "the command bar holds the person's short card there",
	"embedding_queue":             "each save of a text queues its embedding there",
	"going_run_grants":            "a run of the command bar is recorded there",
	"meaning_vectors":             "the search by meaning reads it. With the table closed, dispatch_meaning_owners_queued still confirms a guessed key of an item that waits for a repair",
	"meaning_vectors_default":     "the search by meaning reads it",
	"meaning_vectors_fill":        "the search by meaning reads it",
	"reference_excerpt_backoff":   "a document's removal forgets its excerpts there",
	"request_invocation_steps":    "a command claims the keys of its steps there",
	"request_invocations":         "a command claims its id there",
	"request_key_steps":           "a write with an Idempotency-Key records its steps there",
	"request_keys":                "a write with an Idempotency-Key claims its key and keeps its answer there",
	"search_coverage_counts":      "the retirement of the older counts drops it, so no migration closes it",
	"search_coverage_deltas":      "the retirement of the older counts drops it, so no migration closes it",
	"search_items":                "the keyword search reads it",
	"search_items_bm25_terms":     "the keyword search reads it",
	"search_items_queue":          "the check for near copies reads there which items the search index still owes a read",
	"search_items_unwritten":      "the keyword search reads it",
	"search_term_queue":           "a document's removal queues its words there",
	"search_upkeep_mark_texts":    "each delete or change of a document version keeps its former text there",
	"search_upkeep_marks":         "each save of a title or a text marks its change there",
	"search_upkeep_state":         "each save of a title or a text asks there whether to mark its change",
	"search_upkeep_window_ages":   "each save of a text that has a vector takes the vector's age out there",
	"search_word_counts":          "a request may still delete from search_items, and the trigger there takes the words off",
	"search_word_projects":        "a request may still delete from search_items, and the trigger there takes the words off",
	"text_trees":                  "the pages that show a text read its parsed tree there",
	"text_trees_legacy":           "the pages that show a text read its parsed tree there",
	"workflow_run_report_notices": "a worker's report request stores its final refusal and the words of its reason there",
	"writing_check_events":        "the check of a rewritten question is recorded there",
}

func init() {
	for name, use := range rowSecurityClosedLater {
		table := RowSecurityClasses[name]
		table.ClosedLater = use
		RowSecurityClasses[name] = table
	}
}
