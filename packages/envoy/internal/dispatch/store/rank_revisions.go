package store

// IssueRankRevisionOf is SQL for the delivery-rank revision of the issue whose key the SQL
// expression key names. The revision advances only when one of the issue's delivery-rank inputs
// changes (migrations 20261212070505 and 20261212070521); an issue with no row is at revision 0.
func IssueRankRevisionOf(key string) string {
	return "coalesce((select revision from delivery_rank_issue_revisions where issue_key = " + key + "), 0)"
}

// ProjectRankRevisionOf is SQL for the delivery-rank revision of the project whose key the SQL
// expression key names. It advances when the project's rank setting or its visibility changes
// (migrations 20261212070554 and 20261212092902); a project with no row is at revision 0.
func ProjectRankRevisionOf(key string) string {
	return "coalesce((select revision from delivery_rank_project_revisions where project_key = " + key + "), 0)"
}

// ProjectRankRevisionJoin is a left join of delivery_rank_project_revisions, as alias, to the
// project whose key the SQL expression key names: a read of many projects reads every revision in
// one joined read rather than a subquery a row, and selects ProjectRankRevisionColumn(alias).
func ProjectRankRevisionJoin(alias, key string) string {
	return " left join delivery_rank_project_revisions " + alias + " on " + alias + ".project_key = " + key
}

// ProjectRankRevisionColumn is the revision ProjectRankRevisionJoin's row alias holds, 0 for a
// project with no row, as ProjectRankRevisionOf answers it.
func ProjectRankRevisionColumn(alias string) string {
	return "coalesce(" + alias + ".revision, 0)"
}
