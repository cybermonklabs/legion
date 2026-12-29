-- replaces: 20261227025657_delivery_rank_delivery_inputs.up.sql sha256:c31e81bebb840d88736db1e22e69b07f82cede187866e9bcd4f1146cae78e04c
-- Delivery and plan writes can move a project's order without an issue update. Stage the
-- affected owners per transaction and take their revision locks in key order at commit.
set local lock_timeout = '500ms';

-- Keep the done-only rule until deployment has verified removal of the deploy-only starts.
create function issue_planned_blocker_delivery_enabled() returns boolean
  language sql immutable parallel safe as $$ select false $$;

-- legion-envoy-v58.0.2 has no caller of this function. The original and
-- this rename shipped together. The next statement keeps the original
-- SQL signature for callers and answers by the done-only rule until cutover.
-- squawk-ignore renaming-object
alter function issue_unmet_blockers(jsonb) rename to issue_unmet_planned_blockers;

create function issue_unmet_blockers(blocker_facts jsonb)
returns text[] language sql immutable parallel safe as $$
  select case when issue_planned_blocker_delivery_enabled() then issue_unmet_planned_blockers(blocker_facts)
         else (select coalesce(array_agg(blocker.key order by blocker.key), '{}')
                 from jsonb_each(blocker_facts) as blocker(key, fact)
                where coalesce(fact->>'status', fact #>> '{}') <> 'done')
         end
$$;

create table delivery_rank_order_wakes (
  writer bigint not null default txid_current(),
  project_key text not null,
  advanced boolean not null default false,
  primary key (writer, project_key)
);

create function delivery_rank_order_projects(seeds text[]) returns setof text language sql stable as $$
  with recursive reached(key) as (
    select unnest(seeds)
    union
    select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
  ), affected(key) as (
    select key from reached
    union
    select l.issue_key from issue_links l where l.kind = 'blocked_by' and l.target_key = any(seeds)
  )
  select distinct i.project_key from affected a join issues i on i.key = a.key
$$;

create function delivery_rank_queue_inputs() returns trigger language plpgsql as $$
declare
  seeds text[];
begin
  if not issue_planned_blocker_delivery_enabled() then
    return null;
  end if;
  if tg_table_name = 'merge_window_repositories' then
    if (old.repo, old.default_branch) is not distinct from (new.repo, new.default_branch) then
      return null;
    end if;
    select array_agg(distinct h.issue_key) into seeds from pull_request_heads h
      where lower(h.repo) in (old.repo, new.repo) and h.state = 'merged' and h.issue_key is not null;
  elsif tg_table_name = 'events' then
    seeds := array[new.issue_key];
  else
    if tg_table_name = 'workflow_task_slots' then
      if (old.issue_key, old.task_key, old.task_id, old.merges, old.cancelled, old.attempt, old.result_attempt)
         is not distinct from
         (new.issue_key, new.task_key, new.task_id, new.merges, new.cancelled, new.attempt, new.result_attempt) then
        return null;
      end if;
    elsif tg_table_name = 'pull_request_heads' then
      if (old.issue_key, old.repo, old.number, old.head_sha, old.state, old.base_ref, old.merge_commit_sha, old.attribution_complete)
         is not distinct from
         (new.issue_key, new.repo, new.number, new.head_sha, new.state, new.base_ref, new.merge_commit_sha, new.attribution_complete) then
        return null;
      end if;
    elsif tg_table_name = 'workflow_task_pull_requests' then
      if (old.issue_key, old.task_key, old.repo, old.number) is not distinct from (new.issue_key, new.task_key, new.repo, new.number) then
        return null;
      end if;
    end if;
    seeds := array[old.issue_key, new.issue_key];
  end if;
  if exists (select from issue_links where kind = 'blocked_by' and target_key = any(seeds)) then
    insert into delivery_rank_order_wakes (project_key)
      select delivery_rank_order_projects(seeds) on conflict do nothing;
  end if;
  return null;
end $$;

create function delivery_rank_commit_inputs() returns trigger language plpgsql as $$
declare
  owner_key text;
begin
  for owner_key in
    with claimed as (
      update delivery_rank_order_wakes set advanced = true where writer = new.writer and not advanced
      returning project_key
    ) select project_key from claimed order by project_key
  loop
    perform delivery_rank_advance_project(owner_key);
  end loop;
  if found then
    perform pg_notify('dispatch_rank_orders', '');
  end if;
  return null;
end $$;

create constraint trigger delivery_rank_commit_inputs after insert on delivery_rank_order_wakes
  deferrable initially deferred for each row execute function delivery_rank_commit_inputs();

create trigger delivery_rank_plan_inputs after insert or update of issue_key, task_key, task_id, merges, cancelled, attempt, result_attempt or delete on workflow_task_slots
  for each row execute function delivery_rank_queue_inputs();
create trigger delivery_rank_binding_inputs after insert or update of issue_key, task_key, repo, number or delete on workflow_task_pull_requests
  for each row execute function delivery_rank_queue_inputs();
create trigger delivery_rank_pull_inputs after insert or update of issue_key, repo, number, head_sha, state, base_ref, merge_commit_sha, attribution_complete or delete on pull_request_heads
  for each row execute function delivery_rank_queue_inputs();
create trigger delivery_rank_base_inputs after insert or update of repo, default_branch or delete on merge_window_repositories
  for each row execute function delivery_rank_queue_inputs();
create trigger delivery_rank_finalization_inputs after insert on events
  for each row when (new.type = 'pull_request.finalized' and new.payload @> '{"protected":true}')
  execute function delivery_rank_queue_inputs();
create trigger delivery_rank_report_inputs after insert or update of state, result_pull_request or delete on workflow_run_reports
  for each row execute function delivery_rank_queue_inputs();
create trigger delivery_rank_launch_inputs after insert or update of placement or delete on workflow_run_launches
  for each row execute function delivery_rank_queue_inputs();
