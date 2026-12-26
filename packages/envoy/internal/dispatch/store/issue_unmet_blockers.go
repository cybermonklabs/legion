package store

// IssueBlockerFact is the fact issue_unmet_blockers (migration 20261225132501) judges for one
// blocker: target is the alias of the blocker's issues row, delivery the alias of its
// protected-delivery counts, and dependent the SQL of the key of the issue it blocks. Beside the
// blocker's status the fact carries how many pull requests Dispatch attributes to it
// (integrations), how many of those merged into their repository's protected base (qualified),
// how many tasks its plan has yet to run (owed), and whether the issue it blocks delegates it, as
// its own child. IssueBlockerDeliveryJoin(target) answers the counts of the row target.
func IssueBlockerFact(target, delivery, dependent string) string {
	return `jsonb_build_object(
			'status', ` + target + `.status,
			'delegated', ` + target + `.parent_key = (` + dependent + `),
			'integrations', ` + delivery + `.integrations,
			'qualified', ` + delivery + `.qualified,
			'owed', ` + delivery + `.owed)`
}

// IssueBlockerDeliveryJoin joins the protected-delivery evidence of the blocker whose issues row
// is the alias target, which IssueBlockerFact reads. A pull request Dispatch attributes to the
// issue is one of its planned integrations, and it qualifies only merged into the protected base
// of its repository, the base the merge window holds as its default branch: an open pull request,
// an attribution Dispatch has not finished and a merge into an intermediate base each count as a
// planned integration that has not qualified (R51). A task of the issue's plan that has run no
// attempt owes work, and its integration is not open yet.
func IssueBlockerDeliveryJoin(target string) string {
	return ` left join lateral (
			select count(*) as integrations,
			       count(*) filter (
			         where delivery_head.attribution_complete and delivery_head.state = 'merged'
			           and delivery_head.merge_commit_sha <> ''
			           and delivery_repo.default_branch = delivery_head.base_ref) as qualified,
			       (select count(*) from workflow_task_slots delivery_slot
			         where delivery_slot.issue_key = ` + target + `.key and delivery_slot.closed_at is null
			           and not delivery_slot.cancelled and delivery_slot.attempt is null) as owed
			  from pull_request_heads delivery_head
			  left join merge_window_repositories delivery_repo on delivery_repo.repo = lower(delivery_head.repo)
			 where delivery_head.issue_key = ` + target + `.key
		) ` + target + `_delivery on true`
}

// IssueUnmetBlockersOf is the SQL text[] of the unmet blockers of the issue keyed by key: the
// issue's blocked_by targets and the fact of each, passed to issue_unmet_blockers (migration
// 20261225132501), which holds the rule. It names issue_links and issues in the statement itself,
// so a read at a past time reads the shadows of both (asof.Bind).
func IssueUnmetBlockersOf(key string) string {
	return `issue_unmet_blockers((select jsonb_object_agg(unmet_link.target_key, ` +
		IssueBlockerFact("unmet_target", "unmet_target_delivery", key) + `)
		from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key` +
		IssueBlockerDeliveryJoin("unmet_target") + `
		where unmet_link.issue_key = ` + key + ` and unmet_link.kind = 'blocked_by'))`
}
