-- 20261229193920_delivery_rank_readable_orders.up.sql - a project's stored order counts its own issues and public ones.
--
-- An issue of a private project counts in the order of its own project alone, and a path through it reaches no other
-- project (delivery_rank_order_projects). So a delivery input of such an issue raises the revision of no other project.
--
-- Which projects count an issue changes with a switch of visibility. A delivery input therefore stages its issue, and the
-- commit finds the projects. It first locks the revision of each project that links reach whatever its visibility
-- (delivery_rank_lock_set): a switch locks the same rows, so the commit reads the visibility that stands.
--
-- A write locks the revision rows of its set in one statement, in key order (delivery_rank_lock_revisions). A link can
-- commit while a raise waits for one of them and lead to a lower key. So delivery_rank_raise_orders takes its set in a
-- subtransaction and finds the set again in a new snapshot, which READ COMMITTED gives each statement. Where the set grew,
-- the rollback gives back every row of the attempt, the inserted ones too, before the next attempt waits for the larger
-- set. Each such attempt adds a project, so the attempts end. A set that did not grow is final: a write of a link locks the
-- revision of its issue's project before it commits. The lock that writers of links share (lockDeploymentIssueDependencies
-- in api/issue_parent.go) cannot hold the set still: they take it before their owner locks, and a delivery reaches its
-- commit holding owner locks.
--
-- A fixed snapshot never shows such a link. So the search for the connected projects refuses every isolation but READ
-- COMMITTED (delivery_rank_read_committed), as issue_resolved_recompute does, whether or not another write competes. A
-- delivery input is refused before it looks for an issue that waits on it.
--
-- Two UPDATE statements of one transaction that each switch a project are two sets: the second waits while the transaction
-- holds the rows of the first. One UPDATE of both projects takes one set.
--
-- A switch between public and private raises, in its own transaction, the revision of each project that counts the switched
-- project's issues while it is public, and stages a wake for each. The publisher computes the order and announces it. A
-- project that is switched alone gets no wake: its own order counts its issues either way, and project.access_changed
-- carries its revision.
--
-- One UPDATE can switch several projects, and their raises are one set of locks. So the trigger fires once for a statement
-- and reads the switched projects from its transition tables. A trigger on named columns can have none, so this one fires
-- on each update of projects and leaves at once where no visibility changed.
--
-- A wake without seeds comes from a statement of the release before, which names the project itself.
--
-- The trigger functions run as their owner, since the login whose write fires them can see too few issues to find the
-- projects and has no right to raise a revision. Each has a fixed search_path and is closed to PUBLIC.
--
-- The new column takes ACCESS EXCLUSIVE on delivery_rank_order_wakes for the catalog write. Only the publisher and the
-- staging writes, all short, hold that table. `create or replace trigger` takes SHARE ROW EXCLUSIVE on projects, which
-- blocks the writers of projects for the catalog write and no reader. The rest changes functions alone.
set local lock_timeout = '500ms';

alter table public.delivery_rank_order_wakes add column seeds text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (seeds) on public.delivery_rank_order_wakes to dispatch_reader;
  end if;
end
$$;

create function public.delivery_rank_read_committed(p_function text) returns void language plpgsql stable as $$
declare
  v_isolation text := pg_catalog.current_setting('transaction_isolation');
begin
  if v_isolation <> 'read committed' then
    raise exception
      '% requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss a link that another write committed while it waited on a delivery-rank revision',
      p_function, v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
end $$;

create function public.delivery_rank_linked_projects(seeds text[]) returns setof text language plpgsql stable as $$
begin
  perform delivery_rank_read_committed('delivery_rank_linked_projects');
  return query
    with recursive reached(key) as (
      select unnest(seeds)
      union
      select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
    ), affected(key) as (
      select r.key from reached r
      union
      select l.issue_key from issue_links l where l.kind = 'blocked_by' and l.target_key = any(seeds)
    )
    select distinct i.project_key from affected a join issues i on i.key = a.key;
end $$;

create function public.delivery_rank_order_projects(seeds text[], shown text[]) returns setof text language sql stable as $$
  with recursive counted(project_key, private_key) as (
    select key, case when visibility = 'private' and key <> all(shown) then key end from projects
  ), reached(key, project_key, private_key) as (
    select i.key, i.project_key, c.private_key
    from issues i join counted c on c.project_key = i.project_key
    where i.key = any(seeds)
    union
    select i.key, i.project_key, coalesce(r.private_key, c.private_key)
    from reached r
    join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
    join issues i on i.key = l.target_key
    join counted c on c.project_key = i.project_key
    where r.private_key is null or c.private_key is null or c.private_key = r.private_key
  )
  select project_key from reached where private_key is null or private_key = project_key
  union
  select i.project_key
  from issues s
  join counted c on c.project_key = s.project_key
  join issue_links l on l.target_key = s.key and l.kind = 'blocked_by'
  join issues i on i.key = l.issue_key
  where s.key = any(seeds) and (c.private_key is null or c.private_key = i.project_key)
$$;

create or replace function public.delivery_rank_order_projects(seeds text[]) returns setof text language plpgsql stable as $$
begin
  perform delivery_rank_read_committed('delivery_rank_order_projects');
  return query select * from delivery_rank_order_projects(seeds, '{}'::text[]);
end $$;

create function public.delivery_rank_lock_set(named text[], changed text[]) returns text[] language sql stable as $$
  select array(select unnest(named) union select p from delivery_rank_linked_projects(changed) p order by 1)
$$;

create function public.delivery_rank_lock_revisions(projects text[]) returns void language sql as $$
  insert into delivery_rank_project_revisions as stored (project_key, revision)
    select p, 0 from unnest(projects) p order by p
    on conflict (project_key) do update set revision = stored.revision where false
$$;
revoke execute on function public.delivery_rank_lock_revisions(text[]) from public;

create function public.delivery_rank_raise_orders(named text[], changed text[], shown text[]) returns setof text
language plpgsql as $$
declare
  linked text[];
  reached text[];
  owner_key text;
begin
  select delivery_rank_lock_set(named, changed) into linked;
  loop
    begin
      perform delivery_rank_lock_revisions(linked);
      select delivery_rank_lock_set(linked, changed) into reached;
      exit when reached <@ linked;
      raise sqlstate 'RO001';
    exception when sqlstate 'RO001' then
      linked := reached;
    end;
  end loop;
  for owner_key in
    select unnest(named) union select p from delivery_rank_order_projects(changed, shown) p order by 1
  loop
    perform delivery_rank_advance_project(owner_key);
    return next owner_key;
  end loop;
end $$;
revoke execute on function public.delivery_rank_raise_orders(text[], text[], text[]) from public;

create function public.delivery_rank_stage_inputs(changed text[]) returns void language sql as $$
  insert into delivery_rank_order_wakes as staged (project_key, seeds)
    select project_key, array_agg(key order by key) from issues where key = any(changed) group by project_key order by project_key
    on conflict (writer, project_key) do update
      set seeds = coalesce(staged.seeds, '{}') || excluded.seeds, advanced = false
      where staged.seeds is null or not staged.seeds @> excluded.seeds
$$;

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
  perform delivery_rank_read_committed('delivery_rank_queue_inputs');
  if exists (select from issue_links where kind = 'blocked_by' and target_key = any(seeds)) then
    perform delivery_rank_stage_inputs(seeds);
  end if;
  return null;
end $$;
revoke execute on function public.delivery_rank_queue_inputs() from public;

create or replace function public.delivery_rank_commit_inputs() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  named text[];
  changed text[];
begin
  with claimed as (
    delete from delivery_rank_order_wakes where writer = new.writer and not advanced returning project_key, seeds
  )
  select array(select project_key from claimed where seeds is null), array(select distinct unnest(seeds) from claimed)
    into named, changed;
  if named = '{}' and changed = '{}' then
    return null;
  end if;
  insert into delivery_rank_order_wakes (writer, project_key, advanced)
    select new.writer, raised, true from delivery_rank_raise_orders(named, changed, '{}') raised
    on conflict (writer, project_key) do update set advanced = true;
  perform pg_notify('dispatch_rank_orders', '');
  return null;
end $$;
revoke execute on function public.delivery_rank_commit_inputs() from public;

create or replace function public.delivery_rank_visibility_revision() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  switched text[];
begin
  select array_agg(n.key order by n.key) into switched
    from new_rows n join old_rows o on o.key = n.key
    where n.visibility is distinct from o.visibility;
  if switched is null then
    return null;
  end if;
  insert into delivery_rank_order_wakes (project_key, advanced)
    select raised, true
    from delivery_rank_raise_orders(switched, array(select key from issues where project_key = any(switched)), switched) raised
    where cardinality(switched) > 1 or raised <> switched[1]
    on conflict do nothing;
  perform pg_notify('dispatch_rank_orders', '');
  return null;
end $$;
revoke execute on function public.delivery_rank_visibility_revision() from public;
create or replace trigger delivery_rank_visibility_revision after update on public.projects
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.delivery_rank_visibility_revision();
