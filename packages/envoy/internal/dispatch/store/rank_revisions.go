package store

func IssueRankRevisionOf(key string) string {
	return "coalesce((select revision from delivery_rank_issue_revisions where issue_key = " + key + "), 0)"
}

func ProjectRankRevisionOf(key string) string {
	return "coalesce((select revision from delivery_rank_project_revisions where project_key = " + key + "), 0)"
}

const ProjectRankRevisionJoin = " left join delivery_rank_project_revisions rank_revision on rank_revision.project_key = p.key"

const ProjectRankRevisionColumn = "coalesce(rank_revision.revision, 0)"
