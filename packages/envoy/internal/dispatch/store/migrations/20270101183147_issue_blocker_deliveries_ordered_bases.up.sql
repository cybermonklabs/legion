-- A blocker and a task that waits on it must settle at the same ordered merge.
-- The attributed join follows store.AttributedPullRequestMergeTargetJoin.
create or replace function public.issue_blocker_deliveries(blockers text[])
returns table (blocker text, integrations bigint, qualified bigint, owed bigint)
language plpgsql stable strict parallel safe rows 50
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
begin
  return query
  with slots as materialized (
    select slot.issue_key, slot.task_key, slot.merges and not slot.cancelled as merging,
           slot.merges is null and not slot.cancelled and slot.task_id <> slot.task_key as unstamped,
           report.id as receipt, report.run_id, report.task_decision, report.commit_id, report.result_pull_request,
           report.pull_repository_id, report.pull_request_id, report.pull_identity_checked,
           (launch.placement->>'repository_id')::bigint as launch_repository_id,
           (launch.placement->>'pull_id')::bigint as launch_pull_id,
           lower(coalesce(report.result_pull_request->>'repository', launch.placement->>'repository')) as reported_repo,
           coalesce((report.result_pull_request->>'number')::int, nullif((launch.placement->>'pull_request')::int, 0)) as reported_number
      from workflow_task_slots slot
      left join lateral (
        select run.id, run.run_id, run.launch, run.task_decision, run.commit_id, run.result_pull_request,
               run.pull_repository_id, run.pull_request_id, run.pull_identity_checked
          from workflow_run_reports run
         where run.issue_key = slot.issue_key and run.run_id = coalesce(slot.attempt, slot.result_attempt)
           and run.state in ('accepted', 'applied')
         order by run.seq desc limit 1
      ) report on true
      left join lateral (
        select placed.placement from workflow_run_launches placed
         where placed.issue_key = slot.issue_key and placed.run_id = report.run_id and placed.launch = report.launch
      ) launch on true
     where slot.issue_key = any(blockers)
  ), judged as materialized (
    select slot.issue_key, slot.unstamped,
           slot.merging and not exists (
             select from workflow_task_attempts attempt
              where attempt.issue_key = slot.issue_key and attempt.id = slot.run_id
                and slot.task_decision = 'pass' and slot.commit_id = ''
                and coalesce(slot.result_pull_request, 'null') in ('null', '[]')
                and coalesce(attempt.task->'dependency_inputs', 'null') in ('null', '[]')
                and not exists (select from workflow_run_launches placed
                      where placed.issue_key = slot.issue_key and placed.run_id = slot.run_id
                        and (placed.placement->>'pull_request')::int > 0)
                and not exists (select from workflow_task_attempt_inputs input
                      where input.issue_key = slot.issue_key and input.attempt = slot.run_id)
                and not exists (select from workflow_task_failure_rounds round
                      where round.issue_key = slot.issue_key and round.merged_into is null and slot.run_id = any(round.failed))
                and not exists (select from workflow_task_pull_requests binding
                      where binding.issue_key = slot.issue_key and binding.task_key = slot.task_key)
                and not exists (select from issue_links link
                      where link.issue_key = slot.issue_key and link.kind = 'blocked_by')
                and exists (
                  select from (
                    select node.attributes from workflow_tuples part
                      join workflow_nodes node on node.kind = part.from_kind and node.id = part.from_id
                     where part.to_kind = 'issue' and part.to_id = slot.issue_key
                       and part.kind = 'part_of' and part.from_kind = 'plan' and part.asserted
                     order by coalesce((node.attributes->>'generation')::bigint, 0) desc, node.made_at desc, node.id collate "C" desc
                     limit 1
                  ) plan
                  cross join lateral jsonb_array_elements(case when jsonb_typeof(plan.attributes->'tasks') = 'array'
                    then plan.attributes->'tasks' else '[]' end) task(body)
                  where coalesce(nullif(task.body->>'slot_key', ''), nullif(task.body->>'block_id', ''), 'default/' || (task.body->>'id')) = slot.task_key
                    and coalesce(task.body->'needs', 'null') in ('null', '[]')
                    and coalesce(task.body->'attests', 'null') in ('null', '[]')
                    and coalesce(task.body->'qualified_needs', 'null') in ('null', '[]')
                    and coalesce(task.body->>'child_issue', '') = ''
                    and coalesce((task.body->>'pull_request')::int, 0) = 0)
                and not exists (
                  select from events accepted
                  cross join lateral (
                    select snapshot.payload->'blocked_by' as blockers from events snapshot
                     where snapshot.issue_key = accepted.issue_key and snapshot.seq < accepted.seq
                       and jsonb_typeof(snapshot.payload->'blocked_by') = 'array'
                     order by snapshot.seq desc limit 1
                  ) basis
                  where accepted.issue_key = slot.issue_key and accepted.type = 'workflow.report.accepted'
                    and accepted.payload->>'receipt' = slot.receipt::text
                    and jsonb_array_length(basis.blockers) > 0
                    and (exists (select from events moved
                           where moved.issue_key = accepted.issue_key and moved.seq > accepted.seq
                             and moved.payload->'changed' ? 'blocked_by')
                      or exists (select from jsonb_array_elements_text(basis.blockers) held(key)
                           join events closed on closed.issue_key = held.key
                           where closed.id > accepted.id and closed.type = 'issue.updated'
                             and closed.payload->'changed' ? 'closed_at'))
                  offset 0)
           ) as merging,
           slot.merging and (exists (
             select from (
               select lower(binding.repo) as repo, binding.number, true as task_binding,
                      binding.original_repository_id, binding.original_pull_request_id
                 from workflow_task_pull_requests binding
                where binding.issue_key = slot.issue_key and binding.task_key = slot.task_key
               union all
               select slot.reported_repo, slot.reported_number, false, null, null
             ) bound
             join pull_request_heads h on lower(h.repo) = bound.repo and h.number = bound.number
             where h.state = 'merged' and h.merge_commit_sha <> '' and not h.base_sha_unordered
               and h.issue_key = slot.issue_key and h.attribution_complete
               and case when slot.receipt is null then bound.task_binding
                      and (bound.original_repository_id is null or h.pull_repository_id = bound.original_repository_id)
                      and (bound.original_pull_request_id is null or h.pull_request_id = bound.original_pull_request_id)
                 else h.pull_repository_id > 0 and h.pull_request_id > 0 and slot.commit_id <> ''
                   and ((h.pull_repository_id, h.pull_request_id) = (slot.pull_repository_id, slot.pull_request_id)
                     or (not slot.pull_identity_checked and slot.pull_repository_id is null and slot.pull_request_id is null
                         and (h.pull_repository_id, h.pull_request_id) = (slot.launch_repository_id, slot.launch_pull_id)))
                   and (h.head_sha = slot.commit_id
                     or exists (select from workflow_merge_inclusions proof
                          where proof.repo = slot.reported_repo and proof.reported_sha = slot.commit_id
                            and proof.head_sha = h.head_sha and proof.merge_sha = h.merge_commit_sha
                            and proof.accepted_attempt = slot.run_id and proof.accepted_report = slot.receipt
                            and proof.repository_id = h.pull_repository_id and proof.pull_number = h.number
                            and proof.pull_request_id = h.pull_request_id and proof.included)
                     or exists (select from workflow_task_carried_heads carried
                          where carried.issue_key = slot.issue_key and carried.receipt_id = slot.receipt
                            and carried.repository = lower(h.repo) and carried.pull_request = h.number
                            and carried.base_ref = h.base_ref and carried.head_sha = h.head_sha
                            and (not carried.joined_withdrawn or carried.landed_sha = h.merge_commit_sha)))
                 end
               and not exists (
                 select 1 from pull_request_heads other
                 where lower(other.repo) = lower(h.repo)
                   and other.number <> h.number
                   and other.base_ref = h.base_ref
                   and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> '')
               and (select final.payload @> jsonb_build_object('head', h.head_sha, 'merge', h.merge_commit_sha,
                             'base', h.base_ref, 'protected', true)
                      from events final
                     where final.issue_key = slot.issue_key and final.type = 'pull_request.finalized'
                       and lower(final.payload->>'repository') = lower(h.repo)
                       and final.payload @> jsonb_build_object('number', h.number, 'state', 'merged')
                     order by final.seq desc limit 1)
           ) or exists (
             select from pull_request_heads h
             join lateral (
               with recursive merge_targets as (
                 select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
                        h.issue_key, h.merged_at, h.attribution_rule, h.pull_repository_id,
                        (h.repo)::text as source_repo, coalesce(h.pull_repository_id, 0)::bigint as expected_repository_id,
                        (false)::boolean as crossed, (false or lower(h.repo) <> lower(h.repo)) as renamed, not h.base_sha_unordered as base_ordered,
                        h.pull_request_id, h.attribution_complete
                 union all
                 select h.depth + 1, candidate.*
                 from merge_targets h
                 cross join lateral (
                   select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
                          other.issue_key, other.merged_at, other.attribution_rule, other.pull_repository_id,
                          h.source_repo, h.expected_repository_id,
                          h.crossed, (h.renamed or lower(other.repo) <> lower(h.source_repo)) as renamed, h.base_ordered and not other.base_sha_unordered,
                          other.pull_request_id, other.attribution_complete
                   from pull_request_heads other
                   where (lower(other.repo) = lower(h.source_repo) or other.pull_repository_id = nullif(h.expected_repository_id, 0))
                     and coalesce(case when h.crossed
                       then coalesce(other.pull_repository_id, 0) > 0 and other.pull_repository_id = h.expected_repository_id
                       else lower(other.repo) = lower(h.source_repo) end, false)
                     and other.number <> h.number
                     and other.base_ref = h.base_ref
                     and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> ''
                     and other.pull_repository_id = h.pull_repository_id and other.pull_request_id > 0
                     and other.pull_request_id <> h.pull_request_id
                   order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
                   limit 1
                 ) candidate
                 where h.depth < 8 and h.state = 'merged'
               )
               select h.repo, h.number, h.issue_key, h.head_sha, h.base_ref, h.pull_repository_id, h.pull_request_id, h.attribution_complete,
                      case when h.base_ordered and h.state = 'merged' and h.merge_commit_sha <> '' and not exists (select 1 from pull_request_heads other
                        where (lower(other.repo) = lower(h.source_repo) or other.pull_repository_id = nullif(h.expected_repository_id, 0))
                          and coalesce(case when h.crossed
                            then coalesce(other.pull_repository_id, 0) > 0 and other.pull_repository_id = h.expected_repository_id
                            else lower(other.repo) = lower(h.source_repo) end, false)
                          and other.number <> h.number
                          and other.base_ref = h.base_ref
                          and other.head_sha = h.merge_commit_sha and h.merge_commit_sha <> '')
                        then h.merge_commit_sha else '' end as merge_commit_sha
               from merge_targets h
               where h.depth > 0
               order by h.depth desc limit 1
             ) landed on h.state = 'merged' and h.attribution_complete and h.pull_repository_id > 0 and h.pull_request_id > 0
               and landed.merge_commit_sha <> '' and landed.attribution_complete and landed.issue_key is not null
             where h.issue_key = slot.issue_key and h.pull_repository_id = slot.pull_repository_id
               and h.pull_request_id = slot.pull_request_id and slot.commit_id <> ''
               and (h.head_sha = slot.commit_id
                 or exists (select from workflow_merge_inclusions proof
                      where proof.repo = lower(slot.result_pull_request->>'repository') and proof.reported_sha = slot.commit_id
                        and proof.head_sha = h.head_sha and proof.merge_sha = landed.merge_commit_sha
                        and proof.accepted_attempt = slot.run_id and proof.accepted_report = slot.receipt
                        and proof.repository_id = h.pull_repository_id and proof.pull_number = h.number
                        and proof.pull_request_id = h.pull_request_id and proof.included)
                 or exists (select from workflow_task_carried_heads carried
                      where carried.issue_key = h.issue_key and carried.receipt_id = slot.receipt
                        and carried.repository = lower(h.repo) and carried.pull_request = h.number
                        and carried.base_ref = h.base_ref and carried.head_sha = h.head_sha
                        and (not carried.joined_withdrawn or carried.landed_sha = h.merge_commit_sha)))
               and (select final.payload @> jsonb_build_object('head', landed.head_sha, 'merge', landed.merge_commit_sha,
                             'base', landed.base_ref, 'protected', true)
                      from events final
                     where final.issue_key = landed.issue_key and final.type = 'pull_request.finalized'
                       and lower(final.payload->>'repository') = lower(landed.repo)
                       and final.payload @> jsonb_build_object('number', landed.number, 'state', 'merged')
                     order by final.seq desc limit 1)
           )) as delivered
      from slots slot
     where slot.merging or slot.unstamped
  )
  select fact.issue_key,
         count(*) filter (where fact.merging),
         count(*) filter (where fact.merging and fact.delivered),
         count(*) filter (where fact.owed)
    from (
      select slot.issue_key, slot.merging, slot.delivered,
             slot.merging and not slot.delivered or slot.unstamped as owed
        from judged slot
      union all
      select head.issue_key, false, false, true
        from pull_request_heads head
       where head.issue_key = any(blockers) and head.state = 'open'
         and not exists (select from workflow_task_pull_requests binding
               where lower(binding.repo) = lower(head.repo) and binding.number = head.number)
         and not exists (select from slots reporter
               where reporter.issue_key = head.issue_key
                 and reporter.reported_repo = lower(head.repo) and reporter.reported_number = head.number)
    ) fact
   group by fact.issue_key;
end
$$;
