package store

// IssueRankRevisionOf reads one subject's scalar under its current viewer, retaining historical shadows at a cut.
func IssueRankRevisionOf(key string) string {
	return "(case when not (select public.dispatch_request_role()) or " + rankRevisionCut + " is not null" +
		" then coalesce((select revision from delivery_rank_issue_revisions where issue_key = " + key + "), 0)" +
		" else public.dispatch_issue_rank_revision(" + key + ") end)"
}

// ProjectRankRevisionOf reads one subject's present scalar under its current viewer.
func ProjectRankRevisionOf(key string) string {
	return "(case when not (select public.dispatch_request_role()) then coalesce((select revision from delivery_rank_project_revisions where project_key = " + key + "), 0)" +
		" else public.dispatch_project_rank_revision(" + key + ") end)"
}

const rankRevisionCut = "nullif('dispatch_rank_revision_cut', 'dispatch_rank_revision_cut')::timestamptz"

// ProjectRankRevisionJoin retains the grouped project revision read for non-request callers.
const ProjectRankRevisionJoin = " left join delivery_rank_project_revisions rank_revision on rank_revision.project_key = p.key"

// ProjectRankRevisionColumn reads an authorized scalar without changing the project list's join shape.
const ProjectRankRevisionColumn = "(case when (select public.dispatch_request_role()) then public.dispatch_project_rank_revision(p.key) else coalesce(rank_revision.revision, 0) end)"
