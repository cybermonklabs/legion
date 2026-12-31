package store

// CompareDeliveries is the SQL that compares the function's facts of every issue with the text it replaced.
func CompareDeliveries() string {
	return `select count(*), coalesce(sum(n.integrations), 0), coalesce(sum(n.qualified), 0), coalesce(sum(n.owed), 0),
		(select count(*) from workflow_task_slots where merges and not cancelled) - coalesce(sum(n.integrations), 0),
		(select count(*) from workflow_task_slots where merges and cancelled),
		count(*) filter (where row(n.*) is distinct from row(o.*)), count(*) filter (where row(n.*) is distinct from row(m.*))
	from (select t.key, t_delivery.* from issues t` + IssueBlockerDecisionJoin("t", "array[t.key]") + `) n
	join (select t.key, t_delivery.* from issues t` + oldIssueBlockerDeliveryJoin("t", "issue_planned_blocker_delivery_enabled()") + `) o on o.key = n.key
	join (select t.key, t_delivery.* from issues t` + IssueBlockerDecisionJoin("t", "array(select key from issues)") + `) m on m.key = n.key`
}

func oldIssueBlockerDeliveryJoin(target, enabled string) string {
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
			                 cross join lateral (` + oldTaskBoundPullOf("delivery_reporter") + `) delivery_reported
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
			    select delivery_planned.merges and not delivery_planned.cancelled and not ` + oldTaskUnchangedOf("delivery_planned") + ` as merging,
			           delivery_planned.merges is null and not delivery_planned.cancelled
			             and delivery_planned.task_id <> delivery_planned.task_key as unstamped,
			           delivery_planned.merges and not delivery_planned.cancelled and (exists (
			             select from (
			               select lower(delivery_binding.repo) as repo, delivery_binding.number
			                 from workflow_task_pull_requests delivery_binding
			                where delivery_binding.issue_key = delivery_planned.issue_key
			                  and delivery_binding.task_key = delivery_planned.task_key
			               union all ` + oldTaskBoundPullOf("delivery_planned") + `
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
			                order by delivery_final.seq desc limit 1)) or ` + oldJoinedTaskDeliveryOf("delivery_planned") + `) as delivered
			      from workflow_task_slots delivery_planned
			     where delivery_planned.issue_key = ` + target + `.key
			  ) delivery_slot
			  having ` + enabled + `
		) ` + target + `_delivery on true`
}

func oldTaskUnchangedOf(slot string) string {
	return `exists (
		select from (` + oldTaskAcceptedReportOf(slot) + `) unchanged_report
		  join workflow_task_attempts unchanged_attempt
		    on unchanged_attempt.issue_key = ` + slot + `.issue_key and unchanged_attempt.id = unchanged_report.run_id
		 where unchanged_report.task_decision = 'pass' and unchanged_report.commit_id = ''
		   and ` + oldJsonEmpty("unchanged_report.result_pull_request") + `
		   and ` + oldJsonEmpty("unchanged_attempt.task->'dependency_inputs'") + `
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
		   and exists (` + oldNewestPlanTaskOf(slot) + `
		           and ` + oldJsonEmpty("unchanged_task.body->'needs'") + ` and ` + oldJsonEmpty("unchanged_task.body->'attests'") + `
		           and ` + oldJsonEmpty("unchanged_task.body->'qualified_needs'") + `
		           and coalesce(unchanged_task.body->>'child_issue', '') = ''
		           and coalesce((unchanged_task.body->>'pull_request')::int, 0) = 0)
		   and not ` + oldBlockerBasisMovedOf(slot, "unchanged_report") + `)`
}

func oldJsonEmpty(value string) string {
	return `coalesce(nullif(` + value + `, '[]'::jsonb), 'null'::jsonb) = 'null'::jsonb`
}

func oldNewestPlanTaskOf(slot string) string {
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

func oldBlockerBasisMovedOf(slot, receipt string) string {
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
		            and unchanged_closed.payload->'changed' ? 'closed_at'))
		 offset 0)`
}

func oldJoinedTaskDeliveryOf(slot string) string {
	return `exists (
		select from (` + oldTaskAcceptedReportOf(slot) + `) accepted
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

// oldTaskBoundPullOf is the SQL of the pull request the slot alias slot's selected result reports,
// as the task reads take it (workflowstore.TaskWorkflow.ReportedPull of TaskResultAttempt): the
// newest accepted or applied report of the slot's attempt, or of its released result attempt,
// gives its result pull request, else the pull request its newest launch was placed on. It answers
// repo, lower-cased, and number, and no row where the result reports none.
func oldTaskBoundPullOf(slot string) string {
	return `select lower(coalesce(bound_report.result_pull_request->>'repository', bound_launch.placement->>'repository')) as repo,
			       coalesce((bound_report.result_pull_request->>'number')::int,
			                nullif((bound_launch.placement->>'pull_request')::int, 0)) as number
			  from (` + oldTaskAcceptedReportOf(slot) + `) bound_report
			  left join lateral (select bound_placed.placement from workflow_run_launches bound_placed
			         where bound_placed.issue_key = ` + slot + `.issue_key
			           and bound_placed.run_id = coalesce(` + slot + `.attempt, ` + slot + `.result_attempt)
			         order by bound_placed.launch desc limit 1) bound_launch on true`
}

func oldTaskAcceptedReportOf(slot string) string {
	return `select bound_run.id, bound_run.run_id, bound_run.result_pull_request, bound_run.commit_id,
			       bound_run.pull_repository_id, bound_run.pull_request_id, bound_run.task_decision
			  from workflow_run_reports bound_run
			 where bound_run.issue_key = ` + slot + `.issue_key
			   and bound_run.run_id = coalesce(` + slot + `.attempt, ` + slot + `.result_attempt)
			   and bound_run.state in ('accepted', 'applied')
			 order by bound_run.seq desc limit 1`
}
