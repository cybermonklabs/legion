package store

// IssueBlockerFact is the fact issue_unmet_blockers (migration 20261225132501) judges for one
// blocker: target is the alias of the blocker's issues row, delivery the alias of its delivery and
// close evidence, and dependent the SQL of the key of the issue it blocks. Beside the blocker's
// status the fact carries the disposition Dispatch recorded for its close (close), how many
// planned protected integrations it has (integrations), how many of those merged into their
// repository's protected base (qualified), how many of its planned merges have not landed (owed),
// and whether the issue it blocks delegates it, as its own child. IssueBlockerDeliveryJoin(target)
// answers all of those for the row target.
func IssueBlockerFact(target, delivery, dependent string) string {
	return `jsonb_build_object(
			'status', ` + target + `.status,
			'close', ` + delivery + `.close_disposition,
			'delegated', ` + target + `.parent_key = (` + dependent + `),
			'integrations', ` + delivery + `.integrations,
			'qualified', ` + delivery + `.qualified,
			'owed', ` + delivery + `.owed)`
}

// IssueBlockerDeliveryJoin joins the delivery and close evidence of the blocker whose issues row
// is the alias target, which IssueBlockerFact reads. A planned protected integration of the issue
// is a pull request Dispatch attributes to it that is not a merge into another base: an open pull
// request, an attribution Dispatch has not finished and a merge whose base is unknown each count
// as a planned integration that has not qualified (R51), and only a merge into the protected base
// of its repository — the base the merge window holds as its default branch — qualifies. A merge
// into an intermediate base is no delivery (R40), and no planned integration either: counted, it
// could never qualify, and an issue that ever merged into an integration branch would block for
// ever.
//
// owed is the issue's planned merges that have not landed: each slot of its selected plan that
// separately merges, less the integrations that qualified. The slots carry that mark from
// workflowstore.SyncTaskPlan, which stamps every slot it writes with workflowstore.Plan
// .SeparatelyMerges and cancels the slot of a task the plan no longer holds, so the rule of which
// tasks merge keeps its one owner and the generated merger and retro slots a run leaves behind,
// which are no task of the plan, mark nothing. A task that merges nothing owes no delivery, and a
// started task whose pull request is not open yet still owes the merge its plan holds.
//
// close_disposition is the mark Dispatch recorded of a done issue's close at its current close
// sequence, the newest issue.closed event of the issue at or before its last_seq: verified,
// ordinary or cancelled, raw, so a close that carries no mark — one from before Dispatch recorded
// one — is told from a close it recorded ordinary. The mark of an issue that is not done belongs
// to a close a reopen undid, and this answers none. issue_unmet_blockers holds what each means
// for a waiter.
func IssueBlockerDeliveryJoin(target string) string {
	return ` left join lateral (
			select count(*) filter (where not delivery_pull.intermediate) as integrations,
			       count(*) filter (where delivery_pull.qualified) as qualified,
			       greatest((select count(*) from workflow_task_slots delivery_slot
			                  where delivery_slot.issue_key = ` + target + `.key
			                    and delivery_slot.merges and not delivery_slot.cancelled)
			                - count(*) filter (where delivery_pull.qualified), 0) as owed,
			       (select delivery_close.payload #>> '{close,disposition}'
			          from events delivery_close
			         where ` + target + `.status = 'done' and delivery_close.issue_key = ` + target + `.key
			           and delivery_close.type = 'issue.closed'
			           and delivery_close.seq <= ` + target + `.last_seq
			         order by delivery_close.seq desc limit 1) as close_disposition
			  from (
			    select delivery_head.attribution_complete and delivery_head.state = 'merged'
			             and delivery_head.merge_commit_sha <> ''
			             and delivery_repo.default_branch = delivery_head.base_ref as qualified,
			           delivery_head.attribution_complete and delivery_head.state = 'merged'
			             and delivery_head.merge_commit_sha <> '' and delivery_head.base_ref <> ''
			             and delivery_repo.default_branch is not null
			             and delivery_repo.default_branch <> delivery_head.base_ref as intermediate
			      from pull_request_heads delivery_head
			      left join merge_window_repositories delivery_repo on delivery_repo.repo = lower(delivery_head.repo)
			     where delivery_head.issue_key = ` + target + `.key
			  ) delivery_pull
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
