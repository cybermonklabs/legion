package store

// IssueRankRevisionOf reads one subject's scalar under its current viewer, retaining historical shadows at a cut.
func IssueRankRevisionOf(key string) string {
	return "(case when " + plainIssueRankRevision + " then " + storedIssueRankRevision(key) +
		" else public.dispatch_issue_rank_revision(" + key + ") end)"
}

// IssueRankRevisionColumn answers as IssueRankRevisionOf does, in a list that holds IssueRankRevisionJoin.
func IssueRankRevisionColumn(key string) string {
	return "(case when " + plainIssueRankRevision + " then " + storedIssueRankRevision(key) +
		" else rank_scalars.revision end)"
}

// IssueRankRevisionJoin reads the scalars of every key of the relation listed in one call, and joins that of key.
func IssueRankRevisionJoin(key, listed string) string {
	return " left join public.dispatch_issue_rank_revisions((select array_agg(listed.key) from " + listed +
		" listed where not (" + plainIssueRankRevision + "))) rank_scalars on rank_scalars.issue_key = " + key
}

// ProjectRankRevisionOf reads one subject's present scalar under its current viewer.
func ProjectRankRevisionOf(key string) string {
	return "(case when not (select public.dispatch_request_role()) then coalesce((select revision from delivery_rank_project_revisions where project_key = " + key + "), 0)" +
		" else public.dispatch_project_rank_revision(" + key + ") end)"
}

const (
	rankRevisionCut        = "nullif('dispatch_rank_revision_cut', 'dispatch_rank_revision_cut')::timestamptz"
	plainIssueRankRevision = "not (select public.dispatch_request_role()) or " + rankRevisionCut + " is not null"
)

func storedIssueRankRevision(key string) string {
	return "coalesce((select revision from delivery_rank_issue_revisions where issue_key = " + key + "), 0)"
}

// ProjectRankRevisionJoin reads the scalars of every listed project: a request's in one call, any other caller's from
// their table.
const ProjectRankRevisionJoin = " left join delivery_rank_project_revisions rank_revision on rank_revision.project_key = p.key" +
	" left join public.dispatch_project_rank_revisions((select array_agg(listed.key) from projects listed" +
	" where (select public.dispatch_request_role()))) rank_scalars on rank_scalars.project_key = p.key"

// ProjectRankRevisionColumn answers as ProjectRankRevisionOf does, in a list that holds ProjectRankRevisionJoin.
const ProjectRankRevisionColumn = "(case when (select public.dispatch_request_role()) then rank_scalars.revision else coalesce(rank_revision.revision, 0) end)"
