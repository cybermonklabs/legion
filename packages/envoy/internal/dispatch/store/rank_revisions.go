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

// ProjectRankRevisionJoin left-joins each project row `p` to its delivery_rank_project_revisions
// row as rank_revision: a read of many projects reads every revision in one joined read rather
// than a subquery a row, and selects ProjectRankRevisionColumn.
const ProjectRankRevisionJoin = " left join delivery_rank_project_revisions rank_revision on rank_revision.project_key = p.key"

// ProjectRankRevisionColumn is the revision ProjectRankRevisionJoin's row holds, 0 for a project
// with no row, as ProjectRankRevisionOf answers it.
const ProjectRankRevisionColumn = "coalesce(rank_revision.revision, 0)"
