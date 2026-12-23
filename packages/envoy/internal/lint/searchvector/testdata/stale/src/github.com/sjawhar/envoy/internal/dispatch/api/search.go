package api

// rowArm no longer reads the search column of search_items.
func rowArm() string { // want `^searchvector: internal/dispatch/api/search\.go: rowArm is an entry of searchvector\.Allowed, and the rule no longer sees it read the search column of search_items: take it off the list$`
	return "search_items_vector(s.kind, s.id, s.search) @@ $1"
}
