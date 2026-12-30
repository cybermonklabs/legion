-- Run by hand, and never while a project is private or prepares to be, or while a person is a limited member: the release
-- before counts the issues of every project in each stored order.
create or replace function public.delivery_rank_visibility_revision() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform delivery_rank_advance_project(new.key);
  return null;
end $$;
create or replace trigger delivery_rank_visibility_revision after update of visibility on public.projects
  for each row when (old.visibility is distinct from new.visibility)
  execute function public.delivery_rank_visibility_revision();

create or replace function public.delivery_rank_commit_inputs() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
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

create or replace function public.delivery_rank_queue_inputs() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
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

create or replace function public.delivery_rank_order_projects(seeds text[]) returns setof text
language sql stable
set search_path = pg_catalog, public, pg_temp
as $$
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

drop function public.delivery_rank_stage_inputs(text[]);
drop function public.delivery_rank_raise_orders(text[], text[], text[]);
drop function public.delivery_rank_border_issues(text[]);
drop function public.delivery_rank_lock_revisions(text[]);
drop function public.delivery_rank_lock_set(text[], text[]);
drop function public.delivery_rank_order_projects(text[], text[]);
drop function public.delivery_rank_linked_projects(text[]);
drop function public.delivery_rank_read_committed(text);

alter table public.delivery_rank_order_wakes drop column seeds;
