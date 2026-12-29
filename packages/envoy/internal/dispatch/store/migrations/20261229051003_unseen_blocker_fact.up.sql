-- An issue is eligible by all of its blockers, also by one whose row a policy hides from the reader. This judges that
-- one blocker as the tables' owner, by the text of store.IssueBlockerFact and store.IssueBlockerDecisionJoin, and
-- answers only whether issue_unmet_blockers leaves it unmet: no status, close or count of the hidden issue.
-- It answers null unless the blocker is linked to a dependent that the viewer can read, so that a caller learns
-- nothing about an issue by its key alone.
create function public.dispatch_unseen_blocker_unmet(
  blocker text,
  dependent text
) returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select cardinality(public.issue_unmet_blockers(jsonb_build_object(i.key, jsonb_build_object(
    'status', i.status,
    'close', i_delivery.close_disposition,
    'delegated', i.parent_key = (dependent),
    'integrations', i_delivery.integrations,
    'qualified', i_delivery.qualified,
    'owed', i_delivery.owed)))) > 0
  from public.issues i
  left join lateral (
    select
      count(*) filter (where delivery_slot.merging) as integrations,
      count(*) filter (where delivery_slot.merging and delivery_slot.delivered) as qualified,
      count(*) filter (where delivery_slot.merging and not delivery_slot.delivered or delivery_slot.unstamped)
        + (
          select count(*)
          from public.pull_request_heads delivery_open
          where delivery_open.issue_key = i.key
            and delivery_open.state = 'open'
            and not exists (
              select
              from public.workflow_task_pull_requests delivery_binding
              where lower(delivery_binding.repo) = lower(delivery_open.repo)
                and delivery_binding.number = delivery_open.number)
            and not exists (
              select
              from public.workflow_task_slots delivery_reporter
              cross join lateral (
                select
                  lower(coalesce(bound_report.result_pull_request->>'repository', bound_launch.placement->>'repository')) as repo,
                  coalesce((bound_report.result_pull_request->>'number')::int,
                    nullif((bound_launch.placement->>'pull_request')::int, 0)) as number
                from (
                  select bound_run.id, bound_run.run_id, bound_run.result_pull_request, bound_run.commit_id,
                    bound_run.pull_repository_id, bound_run.pull_request_id
                  from public.workflow_run_reports bound_run
                  where bound_run.issue_key = delivery_reporter.issue_key
                    and bound_run.run_id = coalesce(delivery_reporter.attempt, delivery_reporter.result_attempt)
                    and bound_run.state in ('accepted', 'applied')
                  order by bound_run.seq desc
                  limit 1
                ) bound_report
                left join lateral (
                  select bound_placed.placement
                  from public.workflow_run_launches bound_placed
                  where bound_placed.issue_key = delivery_reporter.issue_key
                    and bound_placed.run_id = coalesce(delivery_reporter.attempt, delivery_reporter.result_attempt)
                  order by bound_placed.launch desc
                  limit 1
                ) bound_launch on true
              ) delivery_reported
              where delivery_reporter.issue_key = i.key
                and delivery_reported.repo = lower(delivery_open.repo)
                and delivery_reported.number = delivery_open.number)
        ) as owed,
      (
        select delivery_close.payload #>> '{close,disposition}'
        from public.events delivery_close
        where i.status = 'done'
          and delivery_close.issue_key = i.key
          and delivery_close.type = 'issue.closed'
          and delivery_close.seq <= i.last_seq
        order by delivery_close.seq desc
        limit 1
      ) as close_disposition
    from (
      select
        delivery_planned.merges and not delivery_planned.cancelled as merging,
        delivery_planned.merges is null and not delivery_planned.cancelled
          and delivery_planned.task_id <> delivery_planned.task_key as unstamped,
        delivery_planned.merges and not delivery_planned.cancelled and (exists (
          select
          from (
            select lower(delivery_binding.repo) as repo, delivery_binding.number
            from public.workflow_task_pull_requests delivery_binding
            where delivery_binding.issue_key = delivery_planned.issue_key
              and delivery_binding.task_key = delivery_planned.task_key
            union all
            select
              lower(coalesce(bound_report.result_pull_request->>'repository', bound_launch.placement->>'repository')) as repo,
              coalesce((bound_report.result_pull_request->>'number')::int,
                nullif((bound_launch.placement->>'pull_request')::int, 0)) as number
            from (
              select bound_run.id, bound_run.run_id, bound_run.result_pull_request, bound_run.commit_id,
                bound_run.pull_repository_id, bound_run.pull_request_id
              from public.workflow_run_reports bound_run
              where bound_run.issue_key = delivery_planned.issue_key
                and bound_run.run_id = coalesce(delivery_planned.attempt, delivery_planned.result_attempt)
                and bound_run.state in ('accepted', 'applied')
              order by bound_run.seq desc
              limit 1
            ) bound_report
            left join lateral (
              select bound_placed.placement
              from public.workflow_run_launches bound_placed
              where bound_placed.issue_key = delivery_planned.issue_key
                and bound_placed.run_id = coalesce(delivery_planned.attempt, delivery_planned.result_attempt)
              order by bound_placed.launch desc
              limit 1
            ) bound_launch on true
          ) delivery_bound
          join public.pull_request_heads delivery_head
            on lower(delivery_head.repo) = delivery_bound.repo and delivery_head.number = delivery_bound.number
          where delivery_head.state = 'merged'
            and delivery_head.merge_commit_sha <> ''
            and (
              select delivery_final.payload @> jsonb_build_object(
                'head', delivery_head.head_sha, 'merge', delivery_head.merge_commit_sha,
                'base', delivery_head.base_ref, 'protected', true)
              from public.events delivery_final
              where delivery_final.issue_key = i.key
                and delivery_final.type = 'pull_request.finalized'
                and lower(delivery_final.payload->>'repository') = lower(delivery_head.repo)
                and delivery_final.payload @> jsonb_build_object('number', delivery_head.number, 'state', 'merged')
              order by delivery_final.seq desc
              limit 1)
        ) or exists (
          select
          from (
            select bound_run.id, bound_run.run_id, bound_run.result_pull_request, bound_run.commit_id,
              bound_run.pull_repository_id, bound_run.pull_request_id
            from public.workflow_run_reports bound_run
            where bound_run.issue_key = delivery_planned.issue_key
              and bound_run.run_id = coalesce(delivery_planned.attempt, delivery_planned.result_attempt)
              and bound_run.state in ('accepted', 'applied')
            order by bound_run.seq desc
            limit 1
          ) accepted
          join public.pull_request_heads h
            on h.issue_key = delivery_planned.issue_key
            and h.pull_repository_id = accepted.pull_repository_id
            and h.pull_request_id = accepted.pull_request_id
          join lateral (
            with recursive merge_targets as (
              select 0 as depth, h.repo, h.number, h.base_ref, h.head_sha, h.state, h.merge_commit_sha,
                h.issue_key, h.merged_at, h.attribution_rule,
                h.pull_repository_id, h.pull_request_id, h.attribution_complete
              union all
              select h.depth + 1, candidate.*
              from merge_targets h
              cross join lateral (
                select other.repo, other.number, other.base_ref, other.head_sha, other.state, other.merge_commit_sha,
                  other.issue_key, other.merged_at, other.attribution_rule,
                  other.pull_repository_id, other.pull_request_id, other.attribution_complete
                from public.pull_request_heads other
                where lower(other.repo) = lower(h.repo)
                  and other.number <> h.number
                  and other.base_ref = h.base_ref
                  and other.head_sha = h.merge_commit_sha
                  and h.merge_commit_sha <> ''
                  and other.pull_repository_id = h.pull_repository_id
                  and other.pull_request_id > 0
                  and other.pull_request_id <> h.pull_request_id
                order by (other.state = 'merged') desc, (other.merge_commit_sha <> '') desc, other.number, other.repo
                limit 1
              ) candidate
              where h.depth < 8 and h.state = 'merged'
            )
            select h.repo, h.number, h.issue_key, h.head_sha, h.base_ref,
              h.pull_repository_id, h.pull_request_id, h.attribution_complete,
              case when h.state = 'merged' and h.merge_commit_sha <> '' and not exists (
                select 1
                from public.pull_request_heads other
                where lower(other.repo) = lower(h.repo)
                  and other.number <> h.number
                  and other.base_ref = h.base_ref
                  and other.head_sha = h.merge_commit_sha
                  and h.merge_commit_sha <> ''
              ) then h.merge_commit_sha else '' end as merge_commit_sha
            from merge_targets h
            where h.depth > 0
            order by h.depth desc
            limit 1
          ) landed
            on h.state = 'merged'
            and h.attribution_complete
            and h.pull_repository_id > 0
            and h.pull_request_id > 0
            and landed.merge_commit_sha <> ''
            and landed.attribution_complete
            and landed.issue_key is not null
          where accepted.commit_id <> ''
            and (
              h.head_sha = accepted.commit_id
              or exists (
                select
                from public.workflow_merge_inclusions proof
                where proof.repo = lower(accepted.result_pull_request->>'repository')
                  and proof.reported_sha = accepted.commit_id
                  and proof.head_sha = h.head_sha
                  and proof.merge_sha = landed.merge_commit_sha
                  and proof.accepted_attempt = accepted.run_id
                  and proof.accepted_report = accepted.id
                  and proof.repository_id = h.pull_repository_id
                  and proof.pull_number = h.number
                  and proof.pull_request_id = h.pull_request_id
                  and proof.included)
              or exists (
                select
                from public.workflow_task_carried_heads carried
                where carried.issue_key = h.issue_key
                  and carried.receipt_id = accepted.id
                  and carried.repository = lower(h.repo)
                  and carried.pull_request = h.number
                  and carried.base_ref = h.base_ref
                  and carried.head_sha = h.head_sha
                  and (not carried.joined_withdrawn or carried.landed_sha = h.merge_commit_sha)))
            and (
              select event.payload @> jsonb_build_object(
                'head', landed.head_sha, 'merge', landed.merge_commit_sha,
                'base', landed.base_ref, 'protected', true)
              from public.events event
              where event.issue_key = landed.issue_key
                and event.type = 'pull_request.finalized'
                and lower(event.payload->>'repository') = lower(landed.repo)
                and event.payload @> jsonb_build_object('number', landed.number, 'state', 'merged')
              order by event.seq desc
              limit 1)
        )) as delivered
      from public.workflow_task_slots delivery_planned
      where delivery_planned.issue_key = i.key
    ) delivery_slot
    having public.issue_planned_blocker_delivery_enabled()
  ) i_delivery on true
  where i.key = blocker
    and exists (
      select 1
      from public.issue_links l
      join public.issues d on d.key = l.issue_key
      where l.issue_key = dependent
        and l.kind = 'blocked_by'
        and l.target_key = blocker
        and (
          not (select public.dispatch_request_role())
          or d.project_key in (select unnest((select public.dispatch_viewer_projects())))
        )
    )
$$;

revoke execute on function public.dispatch_unseen_blocker_unmet(text, text) from public;
grant execute on function public.dispatch_unseen_blocker_unmet(text, text) to dispatch_app;
