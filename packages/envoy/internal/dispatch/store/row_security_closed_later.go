package store

var rowSecurityClosedLater = map[string]string{
	"access_losses":               "a write that takes a project from a person, or limits them, leaves a note of it there",
	"duty_holds":                  "the command bar holds the person's short card there",
	"going_run_grants":            "a run of the command bar is recorded there",
	"request_invocation_steps":    "a command claims the keys of its steps there",
	"request_invocations":         "a command claims its id there",
	"search_coverage_counts":      "the retirement of the older counts drops it, so no migration closes it",
	"search_coverage_deltas":      "the retirement of the older counts drops it, so no migration closes it",
	"search_items":                "the keyword search reads it",
	"search_items_bm25_terms":     "the keyword search reads it",
	"search_items_queue":          "the check for near copies reads there which items the search index still owes a read",
	"search_items_unwritten":      "the keyword search reads it",
	"search_word_counts":          "a request may still delete from search_items, and the trigger there takes the words off",
	"search_word_projects":        "a request may still delete from search_items, and the trigger there takes the words off",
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
