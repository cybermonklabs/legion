-- 20261206095646_row_security_priority_field_writers.up.sql
-- Priority membership and field writers run as the owner, with search_path pinned.
-- The stored membership includes ancestors that a request's viewer does not see.
-- The fields and rank triggers must update those rows even when the table's fast-path policy hides them.
-- The recompute's and the rank trigger's bodies are 20261206095642's, which replaced the recompute
-- with one that also writes each row's rank and creation time, and made the rank trigger's
-- function, each as its invoker. The three other writers' bodies are unchanged from 20261206010100.
-- The lock helpers write no table and remain invoker functions.
--
-- It sorts after 20261206095645, the last of the order migrations. A runner applies migrations in
-- version order, so on a new database a restoration of a lower version runs before
-- 20261206095642, whose create or replace then leaves the recompute running as its invoker. On a
-- database that already ran 20261206095642 it runs after it as well.
--
-- events_session_title keeps its owner rule and its gate for a hidden claimed session.
-- It also takes priority_members_lock_shared before the title row, as 20261206010101 requires.
-- Its gate includes the session-pair, fill-marker and listener-record rules of 20261203200909.
--
-- CREATE OR REPLACE FUNCTION changes only pg_proc and takes no lock on the trigger's table.
-- This migration reads and rewrites no row, so the census admits it at every table size.
-- The trigger definitions stay in place and call these bodies on their next firing.
-- The release before this one sets no viewer and keeps its reads and writes.
-- The role migration 20261210181340 stays last and revokes PUBLIC EXECUTE on priority_members_recompute.

create or replace function public.priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  v_targets text[];
begin
  -- Serialize all writers of priority_members (triggers and fill batches) before any read so each
  -- recompute reads a state strictly after every writer that held this lock before it.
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

create or replace function public.issues_priority_members_delete() returns trigger language plpgsql
security definer set search_path = pg_catalog, public as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_delete', false);
  delete from public.priority_members where issue_key = old.key;
  return null;
end $$;

create or replace function public.issues_priority_members_fields() returns trigger language plpgsql
security definer set search_path = pg_catalog, public as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_fields', false);
  update public.priority_members
  set project_key = new.project_key,
      status = new.status,
      closed_at = new.closed_at,
      claimed = new.claimed_by is not null
  where issue_key = new.key
    and (project_key, status, closed_at, claimed)
        is distinct from (new.project_key, new.status, new.closed_at, new.claimed_by is not null);
  return null;
end $$;

create or replace function public.issues_priority_members_pair() returns trigger language plpgsql
security definer set search_path = pg_catalog, public as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_pair', false);
  update public.priority_members
  set last_seq = new.last_seq,
      last_event_at = new.last_event_at,
      last_event_at_seq = new.last_event_at_seq
  where issue_key = new.key
    and (last_seq, last_event_at, last_event_at_seq)
        is distinct from (new.last_seq, new.last_event_at, new.last_event_at_seq);
  return null;
end $$;

create or replace function public.issues_priority_members_rank() returns trigger language plpgsql
security definer set search_path = pg_catalog, public as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_rank', false);
  update public.priority_members
  set rank = new.rank
  where issue_key = new.key
    and rank is distinct from new.rank;
  return null;
end $$;

create or replace function public.events_session_title() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  perform public.priority_members_lock_shared();
  if /* project access: ClaimedSessionHiddenSQL */ coalesce(nullif(current_setting('dispatch.viewer_open', true), '') is not null
		and (new.actor->>'id') is distinct from public.dispatch_viewer_session()
		and not (public.dispatch_viewer_open() and not public.dispatch_viewer_private())
		and ((public.dispatch_viewer_private() and not exists (
				select 1 from public.session_projects_filled
				offset 0))
			or exists (
				select 1 from public.session_projects tied
				where tied.session_id = (new.actor->>'id') and not public.dispatch_sees_project(tied.project_key)
				offset 0)
			or (not exists (
					select 1 from public.session_projects acted
					where acted.session_id = (new.actor->>'id')
					offset 0)
				and exists (
					select 1 from public.route_roster_session_projects listener
					cross join lateral jsonb_array_elements_text(case when jsonb_typeof(listener.projects->(new.actor->>'id')) = 'array'
						then listener.projects->(new.actor->>'id') else '[]'::jsonb end) as listed (project)
					where listener.id = true and not public.dispatch_sees_project(listed.project)
					offset 0))), false) then
    return null;
  end if;
  insert into public.session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
