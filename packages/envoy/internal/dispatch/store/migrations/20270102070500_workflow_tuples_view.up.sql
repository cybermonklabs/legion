-- 20270102070500_workflow_tuples_view.up.sql — workflow_tuples becomes a view of graph_tuples.
--
-- The same as 20270102070300_priority_tuples_view, for the facts of the work records. Their numbers in
-- graph_tuples are the old ones and 1.5 * 10^12. workflow_step_order holds the number of each step's link
-- to its issue. An update of all its rows here would keep workflow_tuples locked for seconds, so this file
-- restarts the release fill, which calls workflow_sync_step for a few steps at a time. That function drops a
-- row whose number is no link of its step, and writes the row again with the number of the link. Until then
-- a row keeps its old number, which nothing else reads.
--
-- A server of the release before that gets a signal with the number of a fact looks the fact up by it. A
-- number from before this file finds nothing in the view, so the last statement signals each issue whose
-- plan or step somebody wrote within the last minute once more, by its key. It goes back from the newest
-- number and ends after 100 older facts of any kind, because workflow_tuples is locked meanwhile: the copy
-- stored the facts issue by issue, so each further number can cost a read of another page from the disk.
-- The search names no kind and may not sort. PostgreSQL takes the facts of steps and plans among these
-- numbers for a hundredth of what they are, and would read and sort all of them before it gives the first.
set local lock_timeout = '500ms';
lock table public.workflow_tuples in access exclusive mode;
lock table public.workflow_step_fill in share row exclusive mode nowait;

do $$ begin
  if exists (select from public.workflow_tuples) and not exists (
      select from public.table_copies where copy = 'graph_stores' and proved_at is not null) then
    raise exception 'workflow_tuples holds rows that the graph is not proved to hold'
      using hint = 'First run a release that has 20270101055100_graph_store_copy and not this migration, until its job has stored proved_at in table_copies.';
  end if;
end $$;

insert into public.key_fills (table_name, done_at) values ('workflow_tuples', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);

-- legion-envoy-v103.0.0 reads and writes workflow_tuples, and the view of this name keeps both.
-- squawk-ignore ban-drop-table
drop table public.workflow_tuples;
create view workflow_tuples with (security_invoker = true) as
  select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted, project_key, owner, parties,
    target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties
  from graph_tuples where from_kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation');
alter view workflow_tuples alter column asserted set default true;
do $$ begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted, project_key, owner, parties,
    target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) on workflow_tuples to dispatch_reader;
  end if;
end $$;

update public.workflow_step_fill set after_id = '', done = false where singleton;

CREATE OR REPLACE FUNCTION public.graph_step_link()
 RETURNS trigger
 LANGUAGE plpgsql
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  if tg_op in ('DELETE', 'UPDATE') and
    old.from_kind = 'step' and old.kind = 'part_of' and old.to_kind = 'issue' and old.asserted then
    perform public.workflow_sync_step(old.from_id);
    if tg_op = 'DELETE' or old.from_id = new.from_id then
      return null;
    end if;
  end if;
  if tg_op in ('INSERT', 'UPDATE') and
    new.from_kind = 'step' and new.kind = 'part_of' and new.to_kind = 'issue' and new.asserted then
    perform public.workflow_sync_step(new.from_id);
  end if;
  return null;
end
$function$;

CREATE OR REPLACE FUNCTION public.workflow_sync_step(p_id text)
 RETURNS void
 LANGUAGE plpgsql
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
begin
  perform 1 from public.graph_nodes where kind = 'step' and id = p_id for no key update;
  if not found then
    delete from public.workflow_step_order where id = p_id collate "C";
    return;
  end if;

  delete from public.workflow_step_order o where o.id = p_id collate "C" and not exists (
    select 1 from public.graph_tuples t where t.seq = o.edge and t.from_kind = 'step' and t.from_id = p_id
      and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  );

  insert into public.workflow_step_order as o (edge, id, issue, task, generation, started, writer_projects)
  select t.seq, p_id, t.to_id, coalesce(n.attributes->>'task', ''),
    coalesce((n.attributes->>'generation')::bigint, 0),
    coalesce(left(n.attributes->>'started_at', 19) ||
      rpad(split_part(split_part(n.attributes->>'started_at', '.', 2), 'Z', 1), 9, '0'), ''),
    public.workflow_step_writer_projects(n.made_by)
  from public.graph_nodes n
  join public.graph_tuples t on t.from_kind = n.kind and t.from_id = n.id
  where n.kind = 'step' and n.id = p_id and t.kind = 'part_of' and t.to_kind = 'issue' and t.asserted
  on conflict (edge) do update set id = excluded.id, issue = excluded.issue, task = excluded.task,
    generation = excluded.generation, started = excluded.started, writer_projects = excluded.writer_projects
  where (o.id, o.issue, o.task, o.generation, o.started, o.writer_projects) is distinct from
    (excluded.id, excluded.issue, excluded.task, excluded.generation, excluded.started, excluded.writer_projects);
end
$function$;

CREATE OR REPLACE FUNCTION public.issue_blocker_deliveries(blockers text[])
 RETURNS TABLE(blocker text, integrations bigint, qualified bigint, owed bigint)
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE STRICT ROWS 50
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
begin
  return query
  with slots as materialized (
    select slot.issue_key, slot.task_key, slot.merges and not slot.cancelled as merging,
           slot.merges is null and not slot.cancelled and slot.task_id <> slot.task_key as unstamped,
           report.id as receipt, report.run_id, report.task_decision, report.commit_id, report.result_pull_request,
           report.pull_repository_id, report.pull_request_id,
           lower(coalesce(report.result_pull_request->>'repository', launch.placement->>'repository')) as reported_repo,
           coalesce((report.result_pull_request->>'number')::int, nullif((launch.placement->>'pull_request')::int, 0)) as reported_number
      from workflow_task_slots slot
      left join lateral (
        select run.id, run.run_id, run.task_decision, run.commit_id, run.result_pull_request, run.pull_repository_id, run.pull_request_id
          from workflow_run_reports run
         where run.issue_key = slot.issue_key and run.run_id = coalesce(slot.attempt, slot.result_attempt)
           and run.state in ('accepted', 'applied')
         order by run.seq desc limit 1
      ) report on true
      left join lateral (
        select placed.placement from workflow_run_launches placed
         where placed.issue_key = slot.issue_key and placed.run_id = report.run_id
         order by placed.launch desc limit 1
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
                    select node.attributes from graph_tuples part
                      join graph_nodes node on node.kind = part.from_kind and node.id = part.from_id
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
               select lower(binding.repo) as repo, binding.number from workflow_task_pull_requests binding
                where binding.issue_key = slot.issue_key and binding.task_key = slot.task_key
               union all
               select slot.reported_repo, slot.reported_number
             ) bound
             join pull_request_heads head on lower(head.repo) = bound.repo and head.number = bound.number
             where head.state = 'merged' and head.merge_commit_sha <> ''
               and (select final.payload @> jsonb_build_object('head', head.head_sha, 'merge', head.merge_commit_sha,
                             'base', head.base_ref, 'protected', true)
                      from events final
                     where final.issue_key = slot.issue_key and final.type = 'pull_request.finalized'
                       and lower(final.payload->>'repository') = lower(head.repo)
                       and final.payload @> jsonb_build_object('number', head.number, 'state', 'merged')
                     order by final.seq desc limit 1)
           ) or exists (
             select from pull_request_heads h
             join lateral (
             	with recursive merge_targets as (
             		select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
             			h.issue_key, h.merged_at, h.attribution_rule, h.pull_repository_id,
             			(h.repo)::text as source_repo, coalesce(h.pull_repository_id, 0)::bigint as expected_repository_id,
             			(false)::boolean as crossed, (false or lower(h.repo) <> lower(h.repo)) as renamed,
             			h.pull_request_id, h.attribution_complete
             		union all
             		select h.depth + 1, candidate.*
             		from merge_targets h
             		cross join lateral (
             			select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
             				other.issue_key, other.merged_at, other.attribution_rule, other.pull_repository_id,
             				h.source_repo, h.expected_repository_id,
             				h.crossed, (h.renamed or lower(other.repo) <> lower(h.source_repo)) as renamed,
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
             		case when h.state = 'merged' and h.merge_commit_sha <> '' and not exists (select 1 from pull_request_heads other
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
$function$;

-- legion-envoy-v103.0.0 names these functions in the triggers of the dropped table alone.
-- squawk-ignore ban-drop-function
drop function public.workflow_sync_step_link(), public.workflow_truncate_step_order();

do $$ declare fact record; older integer := 0; begin
  set local enable_sort = off;
  for fact in
    select from_kind, from_id, at from public.graph_tuples
    where seq > 1500000000000 and seq < 2000000000000 order by seq desc limit 5000
  loop
    if fact.at <= now() - interval '1 minute' then
      older := older + 1;
      exit when older = 100;
    elsif fact.from_kind in ('step', 'plan') then
      perform pg_notify(case fact.from_kind when 'plan' then 'dispatch_workflow_plans' else 'dispatch_workflow_runs' end, part.to_id)
      from public.graph_tuples part
      where part.from_kind = fact.from_kind and part.from_id = fact.from_id
        and part.kind = 'part_of' and part.to_kind = 'issue' and part.asserted;
    end if;
  end loop;
end $$;
