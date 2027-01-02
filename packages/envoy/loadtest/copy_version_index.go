package main

// copyVersionIndexSet is the text index (GIN) of search_text_versions. The time shift updates every row of that
// table and a replica inserts as many again, and each of them enters its whole text, a page for almost each word.
// No step between the drop and the build finds a row by it: it answers a search alone.
func copyVersionIndexSet(opts copyOptions) copyIndexSet {
	set, _ := copyIndexSets(opts)
	set.table, set.where = "search_text_versions", "a.amname = 'gin'"
	set.step, set.kept = copyStepDropIndex+" search_text_versions", copyScratchSchema+".search_text_versions_indexes"
	return set
}
