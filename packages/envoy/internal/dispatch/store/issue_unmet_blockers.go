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
// A planned merge whose task passed with no commit and no pull request, on inputs that still
// stand, changed nothing and needs no protected write (R40), as task readiness reads it
// (workflowstore's issueDelivery): it is no planned merge here, so it neither fills nor holds the
// wait, and a blocker whose planned merges all changed nothing takes a verified close. Where SQL
// cannot see that the inputs stand (taskUnchangedOf), or until the task reports, the merge is owed.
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
			    select delivery_planned.merges and not delivery_planned.cancelled and not ` + taskUnchangedOf("delivery_planned") + ` as merging,
			           delivery_planned.merges is null and not delivery_planned.cancelled
			             and delivery_planned.task_id <> delivery_planned.task_key as unstamped,
			           delivery_planned.merges and not delivery_planned.cancelled and (exists (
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
			                order by delivery_final.seq desc limit 1)) or ` + joinedTaskDeliveryOf("delivery_planned") + `) as delivered
			      from workflow_task_slots delivery_planned
			     where delivery_planned.issue_key = ` + target + `.key
			  ) delivery_slot
			  having ` + enabled + `
		) ` + target + `_delivery on true`
}

// taskUnchangedOf is the SQL of whether the slot alias slot's selected result changed nothing on
// inputs that still stand (workflowstore's attemptPassStands and attemptInputsStand). It answers
// true only for a result that took no input and still takes none: the newest accepted or applied
// report decided pass at no commit and names no pull request, no launch of the attempt was placed
// on one, no pull request is bound to the slot, no unmerged failure round failed the attempt, the
// attempt recorded no dependency inputs and no input attempts, the issue holds no blocked_by (each
// blocker's delivery is an input of every task), the newest plan's task names no need, attested
// task, other issue's need, child issue or pull request, and the issue's blocked_by basis has not
// moved since the report was accepted (workflowstore's legacyReportBasis, which reads every result
// without dependency inputs).
func taskUnchangedOf(slot string) string {
	return `exists (
		select from (` + taskAcceptedReportOf(slot) + `) unchanged_report
		  join workflow_task_attempts unchanged_attempt
		    on unchanged_attempt.issue_key = ` + slot + `.issue_key and unchanged_attempt.id = unchanged_report.run_id
		 where unchanged_report.task_decision = 'pass' and unchanged_report.commit_id = ''
		   and ` + jsonEmpty("unchanged_report.result_pull_request") + `
		   and ` + jsonEmpty("unchanged_attempt.task->'dependency_inputs'") + `
		   and not exists (select from workflow_run_launches unchanged_launch
		         where unchanged_launch.issue_key = ` + slot + `.issue_key and unchanged_launch.run_id = unchanged_report.run_id
		           and (unchanged_launch.placement->>'pull_request')::int > 0)
		   and not exists (select from workflow_task_attempt_inputs unchanged_input
		         where unchanged_input.issue_key = ` + slot + `.issue_key and unchanged_input.attempt = unchanged_report.run_id)
		   and not exists (select from workflow_task_failure_rounds unchanged_round
		         where unchanged_round.issue_key = ` + slot + `.issue_key and unchanged_round.merged_into is null
		           and unchanged_report.run_id = any(unchanged_round.failed))
		   and not exists (select from workflow_task_pull_requests unchanged_binding
		         where unchanged_binding.issue_key = ` + slot + `.issue_key and unchanged_binding.task_key = ` + slot + `.task_key)
		   and not exists (select from issue_links unchanged_blocked
		         where unchanged_blocked.issue_key = ` + slot + `.issue_key and unchanged_blocked.kind = 'blocked_by')
		   and exists (` + newestPlanTaskOf(slot) + `
		           and ` + jsonEmpty("unchanged_task.body->'needs'") + ` and ` + jsonEmpty("unchanged_task.body->'attests'") + `
		           and ` + jsonEmpty("unchanged_task.body->'qualified_needs'") + `
		           and coalesce(unchanged_task.body->>'child_issue', '') = ''
		           and coalesce((unchanged_task.body->>'pull_request')::int, 0) = 0)
		   and not ` + blockerBasisMovedOf(slot, "unchanged_report") + `)`
}

func jsonEmpty(value string) string {
	return `coalesce(nullif(` + value + `, '[]'::jsonb), 'null'::jsonb) = 'null'::jsonb`
}

// newestPlanTaskOf selects the task of the slot alias slot from the issue's newest plan, the plan
// workflowstore's NewestPlan answers (newestPlanOf there), as unchanged_task(body).
func newestPlanTaskOf(slot string) string {
	return `select from (
		  select unchanged_plan_node.attributes from workflow_tuples unchanged_plan_link
		    join workflow_nodes unchanged_plan_node
		      on unchanged_plan_node.kind = unchanged_plan_link.from_kind and unchanged_plan_node.id = unchanged_plan_link.from_id
		   where unchanged_plan_link.to_kind = 'issue' and unchanged_plan_link.to_id = ` + slot + `.issue_key
		     and unchanged_plan_link.kind = 'part_of' and unchanged_plan_link.from_kind = 'plan' and unchanged_plan_link.asserted
		   order by coalesce((unchanged_plan_node.attributes->>'generation')::bigint, 0) desc,
		            unchanged_plan_node.made_at desc, unchanged_plan_node.id collate "C" desc
		   limit 1) unchanged_plan
		  cross join lateral jsonb_array_elements(case when jsonb_typeof(unchanged_plan.attributes->'tasks') = 'array'
		    then unchanged_plan.attributes->'tasks' else '[]'::jsonb end) unchanged_task(body)
		 where coalesce(nullif(unchanged_task.body->>'slot_key', ''), nullif(unchanged_task.body->>'block_id', ''),
		         'default/' || (unchanged_task.body->>'id')) = ` + slot + `.task_key`
}

// blockerBasisMovedOf is the SQL of whether the blocked_by basis of the report alias receipt moved,
// as workflowstore's legacyReportBasis judges it: the issue held blockers when the report was
// accepted, and since then its blocked_by changed or one of those blockers' closed_at did.
func blockerBasisMovedOf(slot, receipt string) string {
	return `exists (
		select from events unchanged_accepted
		 cross join lateral (
		   select unchanged_snapshot.payload->'blocked_by' as blockers from events unchanged_snapshot
		    where unchanged_snapshot.issue_key = unchanged_accepted.issue_key and unchanged_snapshot.seq < unchanged_accepted.seq
		      and jsonb_typeof(unchanged_snapshot.payload->'blocked_by') = 'array'
		    order by unchanged_snapshot.seq desc limit 1) unchanged_basis
		 where unchanged_accepted.issue_key = ` + slot + `.issue_key and unchanged_accepted.type = 'workflow.report.accepted'
		   and unchanged_accepted.payload->>'receipt' = ` + receipt + `.id::text
		   and jsonb_array_length(unchanged_basis.blockers) > 0
		   and (exists (select from events unchanged_moved
		          where unchanged_moved.issue_key = unchanged_accepted.issue_key and unchanged_moved.seq > unchanged_accepted.seq
		            and unchanged_moved.payload->'changed' ? 'blocked_by')
		     or exists (select from jsonb_array_elements_text(unchanged_basis.blockers) unchanged_blocker(key)
		          join events unchanged_closed on unchanged_closed.issue_key = unchanged_blocker.key
		          where unchanged_closed.id > unchanged_accepted.id and unchanged_closed.type = 'issue.updated'
		            and unchanged_closed.payload->'changed' ? 'closed_at')))`
}

func joinedTaskDeliveryOf(slot string) string {
	return `exists (
		select from (` + taskAcceptedReportOf(slot) + `) accepted
		join pull_request_heads h on h.issue_key = ` + slot + `.issue_key
		  and h.pull_repository_id = accepted.pull_repository_id and h.pull_request_id = accepted.pull_request_id
		` + AttributedPullRequestMergeTargetJoin + `
		where accepted.commit_id <> '' and (
		  h.head_sha = accepted.commit_id or exists (
		    select from workflow_merge_inclusions proof
		    where proof.repo = lower(accepted.result_pull_request->>'repository') and proof.reported_sha = accepted.commit_id
		      and proof.head_sha = h.head_sha and proof.merge_sha = landed.merge_commit_sha
		      and proof.accepted_attempt = accepted.run_id and proof.accepted_report = accepted.id
		      and proof.repository_id = h.pull_repository_id and proof.pull_number = h.number
		      and proof.pull_request_id = h.pull_request_id and proof.included)
		  or exists (select from workflow_task_carried_heads carried
		    where carried.issue_key = h.issue_key and carried.receipt_id = accepted.id
		      and carried.repository = lower(h.repo) and carried.pull_request = h.number
		      and carried.base_ref = h.base_ref and carried.head_sha = h.head_sha
		      and (not carried.joined_withdrawn or carried.landed_sha = h.merge_commit_sha)))
		and (select event.payload @> jsonb_build_object('head', landed.head_sha, 'merge', landed.merge_commit_sha,
		               'base', landed.base_ref, 'protected', true)
		     from events event where event.issue_key = landed.issue_key and event.type = 'pull_request.finalized'
		       and lower(event.payload->>'repository') = lower(landed.repo)
		       and event.payload @> jsonb_build_object('number', landed.number, 'state', 'merged')
		     order by event.seq desc limit 1))`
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
			  from (` + taskAcceptedReportOf(slot) + `) bound_report
			  left join lateral (select bound_placed.placement from workflow_run_launches bound_placed
			         where bound_placed.issue_key = ` + slot + `.issue_key
			           and bound_placed.run_id = coalesce(` + slot + `.attempt, ` + slot + `.result_attempt)
			         order by bound_placed.launch desc limit 1) bound_launch on true`
}

func taskAcceptedReportOf(slot string) string {
	return `select bound_run.id, bound_run.run_id, bound_run.result_pull_request, bound_run.commit_id,
			       bound_run.pull_repository_id, bound_run.pull_request_id, bound_run.task_decision
			  from workflow_run_reports bound_run
			 where bound_run.issue_key = ` + slot + `.issue_key
			   and bound_run.run_id = coalesce(` + slot + `.attempt, ` + slot + `.result_attempt)
			   and bound_run.state in ('accepted', 'applied')
			 order by bound_run.seq desc limit 1`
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
