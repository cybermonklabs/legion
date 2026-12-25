package store

// IssueUnmetBlockersOf is the SQL text[] of the blocked_by targets of the issue keyed by key whose
// status is not done, sorted as blocked_by is, and '{}' where none is: the one rule of an issue's
// eligibility, which every read and event that carries unmet_blockers and eligible computes from
// the rows its own statement reads. It names issue_links and issues in the statement itself, so a
// read at a past time reads the shadows of both (asof.Bind).
func IssueUnmetBlockersOf(key string) string {
	return `coalesce((select array_agg(unmet_link.target_key order by unmet_link.target_key)
		from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key
		where unmet_link.issue_key = ` + key + ` and unmet_link.kind = 'blocked_by' and unmet_target.status <> 'done'), '{}')`
}
