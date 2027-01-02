//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// searchCandidateFunctions found a keyword search's candidates in search_items with the access rule of search_items
// written into them, or only served those that did. The server picks a search's candidates by project as the owner and
// judges each hit at its source row, so no program calls them.
var searchCandidateFunctions = []string{
	"dispatch_search_builtin_candidates", "dispatch_search_condition_words", "dispatch_search_items",
	"dispatch_search_items_policy", "dispatch_search_items_statement", "dispatch_search_items_terms",
	"dispatch_search_project_share",
}

// TestNoFunctionOfTheOldSearchCandidatesStands: a second copy of the access rule of search_items, beside the one that
// the server holds, can drift from it unseen, because nothing calls it any more.
func TestNoFunctionOfTheOldSearchCandidatesStands(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	rows, err := database.Pool.Query(t.Context(), `select p.oid::regprocedure::text from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname = any($1) order by 1`, searchCandidateFunctions)
	if err != nil {
		t.Fatal(err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, function := range standing {
		t.Errorf("the migrated database holds %s, which no program calls", function)
	}
}
