package store

// IssueBlockerFact is the fact issue_unmet_blockers (migration 20261225132501) judges for one
// blocker: target is the alias of the blocker's issues row, delivery the alias of its
// protected-delivery counts, and dependent the SQL of the key of the issue it blocks. Beside the
// blocker's status the fact carries how many planned protected integrations it has
// (integrations), how many of those merged into their repository's protected base (qualified),
// how many tasks of its selected plan have yet to run (owed), and whether the issue it blocks
// delegates it, as its own child. IssueBlockerDeliveryJoin(target) answers the counts of the row
// target.
func IssueBlockerFact(target, delivery, dependent string) string {
	return `jsonb_build_object(
			'status', ` + target + `.status,
			'delegated', ` + target + `.parent_key = (` + dependent + `),
			'integrations', ` + delivery + `.integrations,
			'qualified', ` + delivery + `.qualified,
			'owed', ` + delivery + `.owed)`
}

// IssueBlockerDeliveryJoin joins the protected-delivery evidence of the blocker whose issues row
// is the alias target, which IssueBlockerFact reads. A planned protected integration of the issue
// is a pull request Dispatch attributes to it that is not a merge into another base: an open pull
// request, an attribution Dispatch has not finished and a merge whose base is unknown each count
// as a planned integration that has not qualified (R51), and only a merge into the protected base
// of its repository — the base the merge window holds as its default branch — qualifies. A merge
// into an intermediate base is no delivery (R40), and no planned integration either: counted, it
// could never qualify, and an issue that ever merged into an integration branch would block for
// ever.
//
// A task of the issue's selected plan that has run no attempt owes work, so its integration is
// not open yet. Membership is the plan's own task list (workflowstore.PlanTask.TaskKey over the
// newest asserted `part_of` plan node of the issue, as workflowstore.NewestPlan picks it), the
// same walk the task reads use: the merger and retro slots a run generates are no task of that
// plan and owe it nothing.
func IssueBlockerDeliveryJoin(target string) string {
	return ` left join lateral (
			select count(*) filter (where not delivery_pull.intermediate) as integrations,
			       count(*) filter (where delivery_pull.qualified) as qualified,
			       (select count(*) from workflow_task_slots delivery_slot
			         where delivery_slot.issue_key = ` + target + `.key and delivery_slot.closed_at is null
			           and not delivery_slot.cancelled and delivery_slot.attempt is null
			           and delivery_slot.task_key in (
			             select coalesce(nullif(delivery_task->>'block_id', ''), 'default/' || (delivery_task->>'id'))
			             from (
			               select delivery_plan_node.attributes as plan
			                 from workflow_tuples delivery_plan_link
			                 join workflow_nodes delivery_plan_node
			                   on delivery_plan_node.kind = delivery_plan_link.from_kind
			                  and delivery_plan_node.id = delivery_plan_link.from_id
			                where delivery_plan_link.to_kind = 'issue' and delivery_plan_link.to_id = ` + target + `.key
			                  and delivery_plan_link.kind = 'part_of' and delivery_plan_link.from_kind = 'plan'
			                  and delivery_plan_link.asserted
			                order by (delivery_plan_node.attributes->>'generation')::bigint desc nulls last,
			                         delivery_plan_node.made_at desc, delivery_plan_node.id desc
			                limit 1
			             ) delivery_plan,
			             lateral jsonb_array_elements(coalesce(delivery_plan.plan->'tasks', '[]'::jsonb)) delivery_task
			           )) as owed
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
