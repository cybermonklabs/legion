-- 20261209070044_priority_members_tree_lock_mode.up.sql — one lock-mode rule for the stored
-- projections and the fields priority_members copies from issues.
--
-- Every lock entry point checks dispatch.dependency_locks before choosing its mode. A transaction
-- marked 'tree' holds the trees its recomputes read and found no earlier build live or arriving.
-- Every caller in that transaction takes (hashtext('dispatch-priority-members'), 0) shared, even
-- when a twin set dispatch.priority_members_exclusive or the caller asks for exclusive mode.
-- It never upgrades a shared hold. Unmarked transactions keep their existing rules: recomputes
-- and fills take the key exclusive; stored-field, rank and session-title writers take it shared
-- unless an immediate twin marked the transaction exclusive. All immediate twins stay in place.
--
-- priority_members_recompute is 20261206095642's, writing each row's rank and created_at from its
-- issue, with one step added: in tree mode it takes its target rows in issues FOR SHARE NOWAIT, in
-- key order, after computing the targets and before deleting any membership. A writer of a target's
-- stored fields holds that issue row through its own deferred field triggers. If it committed
-- first, the recompute's next statement sees its fields; if it comes later, it waits for this
-- recompute and then writes the fields onto its rows. A refused row lock raises 40001 with the
-- message the API maps to WRITE_CONFLICT, and the whole transaction rolls back.
--
-- This row lock cannot deadlock: NOWAIT refuses rather than waiting on an in-flight row holder,
-- and after acquiring the rows the recompute runs only deferred triggers, none of which updates
-- issues. FOR SHARE does not conflict with the FOR KEY SHARE lock of a foreign key check.
-- In unmarked, exclusive mode it takes no row lock: the advisory key already orders writers,
-- and waiting on an issue row while holding that key could deadlock with that row's writer at
-- its deferred trigger. issue_resolved_recompute adds no row lock; its inputs change only under
-- the marked write's tree locks or the unmarked recompute's exclusive key.
--
-- Catalog-only: SET and CREATE OR REPLACE FUNCTION read, rewrite and refuse no existing row and
-- lock no existing table. The function bodies run only when called after this migration commits.
set local lock_timeout = '500ms';

create or replace function priority_members_lock() returns void language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.dependency_locks', true) = 'tree' then
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  else
    perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);
  end if;
end $$;

create or replace function priority_members_lock_shared() returns void language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.dependency_locks', true) = 'tree' then
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  elsif pg_catalog.current_setting('dispatch.priority_members_exclusive', true) = 'on' then
    perform public.priority_members_lock();
  else
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  end if;
end $$;

create or replace function priority_members_trigger_lock(p_function text, p_exclusive boolean) returns void language plpgsql as $$
declare
  v_tree boolean := pg_catalog.current_setting('dispatch.dependency_locks', true) = 'tree';
  v_isolation text := pg_catalog.current_setting('transaction_isolation');
begin
  if v_isolation <> 'read committed' then
    raise exception
      '% requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss what a writer of priority_members committed while it waited on the advisory lock',
      p_function, v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  if v_tree then
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  elsif p_exclusive then
    perform public.priority_members_lock();
  else
    perform public.priority_members_lock_shared();
  end if;
end $$;

create or replace function priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql as $$
declare
  v_targets text[];
begin
  -- Tree locks order marked recomputes; the exclusive key orders every other recompute.
  perform public.priority_members_trigger_lock('priority_members_recompute', true);

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

  if p_include_descendants then
    with recursive subtree_walk (key, depth, path, is_cycle) as (
      select i.key, 0, array[i.key], false
      from public.issues i
      where i.key = any(p_root_keys)
      union all
      select c.key, s.depth + 1, s.path || c.key, c.key = any(s.path)
      from subtree_walk s
      join public.issues c on c.parent_key = s.key
      where not s.is_cycle and s.depth < 32
    )
    select array_agg(distinct key) into v_targets from subtree_walk;
  else
    select array_agg(i.key) into v_targets
    from public.issues i
    where i.key = any(p_root_keys);
  end if;

  if v_targets is null or cardinality(v_targets) = 0 then
    return;
  end if;

  if pg_catalog.current_setting('dispatch.dependency_locks', true) = 'tree' then
    begin
      perform 1
      from public.issues
      where key = any(v_targets)
      order by key
      for share nowait;
    exception when lock_not_available then
      raise exception 'priority_members_recompute: a target issue''s row is held by a write in flight'
        using errcode = 'serialization_failure';
    end;
  end if;

  if p_priority_id is not null then
    delete from public.priority_members
    where priority_id = p_priority_id
      and issue_key = any(v_targets);
  else
    delete from public.priority_members
    where issue_key = any(v_targets);
  end if;

  -- Climb at most 32 links along issues.parent_key from every target issue. Because each issue has
  -- at most one parent_key, every target produces at most 33 rows even in the presence of a cycle,
  -- and matches the walk's 32-link depth bound (depth 0 = own, depth 1..32 = inherited).
  with recursive above (issue_key, ancestor_key, depth) as (
    select t.key, t.key, 0
    from unnest(v_targets) as t(key)
    union all
    select a.issue_key, i.parent_key, a.depth + 1
    from above a
    join public.issues i on i.key = a.ancestor_key
    where i.parent_key is not null and a.depth < 32
  ),
  ancestors as materialized (
    select distinct ancestor_key from above
  ),
  seeds as materialized (
    select newest.from_id as issue_key, newest.to_id as priority_id
    from (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue'
        and t.kind = 'advances'
        and t.to_kind = 'priority'
        and t.from_id in (select ancestor_key from ancestors)
        and (p_priority_id is null or t.to_id = p_priority_id)
      order by t.from_id, t.to_id, t.seq desc
    ) newest
    where newest.asserted
  )
  insert into public.priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
                                       last_seq, last_event_at, last_event_at_seq, rank, created_at)
  select s.priority_id,
         a.issue_key,
         bool_or(a.depth = 0) as own,
         bool_or(a.depth > 0) as inherited,
         i.project_key,
         i.status,
         i.closed_at,
         i.claimed_by is not null as claimed,
         i.last_seq,
         i.last_event_at,
         i.last_event_at_seq,
         i.rank,
         i.created_at
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  join public.issues i on i.key = a.issue_key
  group by s.priority_id, a.issue_key, i.key;
end $$;
