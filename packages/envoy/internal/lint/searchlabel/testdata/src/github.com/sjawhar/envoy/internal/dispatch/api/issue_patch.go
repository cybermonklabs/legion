package api

// patch builds a set list at run time, in the shape of the control's planted builder.
func patch(sets []string, set func(string, any)) {
	set("title", "Renamed")     // allowed: a column no label depends on
	set("project_key", "OTHER") // want `^searchlabel: internal/dispatch/api/issue_patch\.go names the column "project_key" in a set\(\.\.\.\) call, the set list of an update that moves an item search_items holds, or its owner, to another owner\. a search scoped`
	set(sets[0], "OTHER")       // allowed: no string literal names the column
	set("title", "project_key") // allowed: the column is no first argument
}
