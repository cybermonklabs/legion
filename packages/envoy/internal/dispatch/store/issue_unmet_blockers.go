package store

// IssueUnmetBlockersOf is the SQL text[] of the unmet blockers of the issue keyed by key: the
// issue's blocked_by targets and their statuses, passed to issue_unmet_blockers (migration
// 20261225132501), which holds the rule. It names issue_links and issues in the statement itself,
// so a read at a past time reads the shadows of both (asof.Bind).
func IssueUnmetBlockersOf(key string) string {
	return `issue_unmet_blockers((select jsonb_object_agg(unmet_link.target_key, unmet_target.status)
		from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key
		where unmet_link.issue_key = ` + key + ` and unmet_link.kind = 'blocked_by'))`
}
