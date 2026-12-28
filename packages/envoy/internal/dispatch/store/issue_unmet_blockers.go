package store

// IssueBlockerFact is the fact issue_unmet_blockers (migration 20261225132501) judges for one
// blocker: target is the alias of the blocker's issues row, delivery the alias of its delivery and
// close evidence, and dependent the SQL of the key of the issue it blocks. Beside the blocker's
// status the fact carries the disposition Dispatch recorded for its close (close), how many
// planned merges its selected plan holds (integrations), how many of those have a bound pull
// request whose protected merge Dispatch finalized (qualified), what still holds the wait (owed),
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
// is the alias target, which IssueBlockerFact reads.
//
// A planned merge is a slot of the issue's selected plan that separately merges and is not
// cancelled: workflowstore.SyncTaskPlan stamps each slot with workflowstore.Plan.SeparatelyMerges
// of the plan it selects, so the merge obligation is the current plan's, never the task an attempt
// was taken under, and a slot the plan no longer holds is cancelled. A planned merge is delivered
// when a pull request bound to its slot merged and the newest pull_request.finalized outcome
// Dispatch recorded for that merge judges it protected, at the head, merge commit and base the
// pull request holds — the identity the dependency reader checks (workflowstore's
// protectedTaskFinalization). The newest outcome is the issue's latest of the pull request's
// repository, number and merged state, the key delivery's finalized writer compares each new
// judgment with: a later correction that judges the merge unprotected (delivery's
// finalizedCorrections, after the repository's default branch moves) takes the delivery back
// until a newer protected outcome restores it. integrations counts the planned merges, qualified
// the delivered ones.
//
// A pull request is bound to a slot by its task's binding (workflow_task_pull_requests) or by
// being the pull request the slot's selected result reports (taskBoundPullOf). One bound to a slot
// that does not merge, or bound to another issue, is proved not to be this issue's planned work,
// and neither fills nor holds the wait. One attributed to the issue and bound nowhere has unresolved
// ownership (R51): merged, it fills no planned merge; open, it holds the wait.
//
// A plan task's slot whose merges is null has not been stamped since the column was added (a
// database that ran the unreleased draft of 20261224235001 holds such slots): whether it merges is
// unknown, so it holds the wait until its issue's next plan write stamps it. A plan task's slot is
// one whose task_id is the task's own id and differs from its key; the merger and retro slots
// SyncTaskPlan generates, and the plan's custody slot (workflowstore.PlanningTaskKey), carry their
// key as their task_id, are no plan task, and hold nothing whatever their stamp. owed counts the
// planned merges not delivered, the unstamped plan-task slots, and the open unbound pull requests.
//
// close_disposition is the mark Dispatch recorded of a done issue's close at its current close
// sequence, the newest issue.closed event of the issue at or before its last_seq: verified,
// ordinary or cancelled, raw, so a close that carries no mark — one from before Dispatch recorded
// one — is told from a close it recorded ordinary. The mark of an issue that is not done belongs
// to a close a reopen undid, and this answers none. issue_unmet_blockers holds what each means
// for a waiter.
func IssueBlockerDeliveryJoin(target string) string {
	return issueBlockerDeliveryJoin(target, "true")
}

// IssueBlockerDecisionJoin avoids scanning delivery tables while the decision uses only status.
func IssueBlockerDecisionJoin(target string) string {
	return issueBlockerDeliveryJoin(target, "issue_planned_blocker_delivery_enabled()")
}

func issueBlockerDeliveryJoin(target, enabled string) string {
	return ` left join lateral (
			select count(*) filter (where delivery_slot.merging) as integrations,
			       count(*) filter (where delivery_slot.merging and delivery_slot.delivered) as qualified,
			       count(*) filter (where delivery_slot.merging and not delivery_slot.delivered or delivery_slot.unstamped)
			         + (select count(*) from pull_request_heads delivery_open
			             where delivery_open.issue_key = ` + target + `.key and delivery_open.state = 'open'
			               and not exists (select from workflow_task_pull_requests delivery_binding
			                 where lower(delivery_binding.repo) = lower(delivery_open.repo)
			                   and delivery_binding.number = delivery_open.number)
			               and not exists (select from workflow_task_slots delivery_reporter
			                 cross join lateral (` + taskBoundPullOf("delivery_reporter") + `) delivery_reported
			                 where delivery_reporter.issue_key = ` + target + `.key
			                   and delivery_reported.repo = lower(delivery_open.repo)
			                   and delivery_reported.number = delivery_open.number)) as owed,
			       (select delivery_close.payload #>> '{close,disposition}'
			          from events delivery_close
			         where ` + target + `.status = 'done' and delivery_close.issue_key = ` + target + `.key
			           and delivery_close.type = 'issue.closed'
			           and delivery_close.seq <= ` + target + `.last_seq
			         order by delivery_close.seq desc limit 1) as close_disposition
			  from (
			    select delivery_planned.merges and not delivery_planned.cancelled as merging,
			           delivery_planned.merges is null and not delivery_planned.cancelled
			             and delivery_planned.task_id <> delivery_planned.task_key as unstamped,
			           delivery_planned.merges and not delivery_planned.cancelled and exists (
			             select from (
			               select lower(delivery_binding.repo) as repo, delivery_binding.number
			                 from workflow_task_pull_requests delivery_binding
			                where delivery_binding.issue_key = delivery_planned.issue_key
			                  and delivery_binding.task_key = delivery_planned.task_key
			               union all ` + taskBoundPullOf("delivery_planned") + `
			             ) delivery_bound
			             join pull_request_heads delivery_head
			               on lower(delivery_head.repo) = delivery_bound.repo and delivery_head.number = delivery_bound.number
			            where delivery_head.state = 'merged' and delivery_head.merge_commit_sha <> ''
			              and (select delivery_final.payload @> jsonb_build_object(
			                    'head', delivery_head.head_sha, 'merge', delivery_head.merge_commit_sha,
			                    'base', delivery_head.base_ref, 'protected', true)
			                from events delivery_final
			                where delivery_final.issue_key = ` + target + `.key and delivery_final.type = 'pull_request.finalized'
			                  and lower(delivery_final.payload->>'repository') = lower(delivery_head.repo)
			                  and delivery_final.payload @> jsonb_build_object('number', delivery_head.number, 'state', 'merged')
			                order by delivery_final.seq desc limit 1)) as delivered
			      from workflow_task_slots delivery_planned
			     where delivery_planned.issue_key = ` + target + `.key
			  ) delivery_slot
			  having ` + enabled + `
		) ` + target + `_delivery on true`
}

// taskBoundPullOf is the SQL of the pull request the slot alias slot's selected result reports,
// as the task reads take it (workflowstore.TaskWorkflow.ReportedPull of TaskResultAttempt): the
// newest accepted or applied report of the slot's attempt, or of its released result attempt,
// gives its result pull request, else the pull request its newest launch was placed on. It answers
// repo, lower-cased, and number, and no row where the result reports none.
func taskBoundPullOf(slot string) string {
	return `select lower(coalesce(bound_report.result_pull_request->>'repository', bound_launch.placement->>'repository')) as repo,
			       coalesce((bound_report.result_pull_request->>'number')::int,
			                nullif((bound_launch.placement->>'pull_request')::int, 0)) as number
			  from (select bound_run.result_pull_request from workflow_run_reports bound_run
			         where bound_run.issue_key = ` + slot + `.issue_key
			           and bound_run.run_id = coalesce(` + slot + `.attempt, ` + slot + `.result_attempt)
			           and bound_run.state in ('accepted', 'applied')
			         order by bound_run.seq desc limit 1) bound_report
			  left join lateral (select bound_placed.placement from workflow_run_launches bound_placed
			         where bound_placed.issue_key = ` + slot + `.issue_key
			           and bound_placed.run_id = coalesce(` + slot + `.attempt, ` + slot + `.result_attempt)
			         order by bound_placed.launch desc limit 1) bound_launch on true`
}

// IssueUnmetBlockersOf is the SQL text[] of the unmet blockers of the issue keyed by key: the
// issue's blocked_by targets and the fact of each, passed to issue_unmet_blockers (migration
// 20261225132501), which holds the rule. It names issue_links and issues in the statement itself,
// so a read at a past time reads the shadows of both (asof.Bind).
func IssueUnmetBlockersOf(key string) string {
	return `issue_unmet_blockers((select jsonb_object_agg(unmet_link.target_key, ` +
		IssueBlockerFact("unmet_target", "unmet_target_delivery", key) + `)
		from issue_links unmet_link join issues unmet_target on unmet_target.key = unmet_link.target_key` +
		IssueBlockerDecisionJoin("unmet_target") + `
		where unmet_link.issue_key = ` + key + ` and unmet_link.kind = 'blocked_by'))`
}
