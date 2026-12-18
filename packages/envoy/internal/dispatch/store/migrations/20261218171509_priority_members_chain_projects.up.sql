-- 20261218171509_priority_members_chain_projects.up.sql — the projects of each row's chain, stored
-- on each row of `priority_members` (20261203101732), the recompute that writes them with the row,
-- the function of the project trigger 20261218171510 creates, and the owner's rights of every
-- function that keeps the table.
--
-- `chain_projects` holds the distinct projects, in byte order (collate "C"), of the issues on the
-- parent chain from the nearest issue at or above the member issue that states the row's priority
-- down to the member issue, the two included: `array[project_key]` where the member issue states
-- the priority itself. It is there for a row-security policy on the table, which would let a
-- reader of some projects read a row whose chain holds only projects it reads, as the walk under
-- row security gives that reader the membership only through issues it reads. The chain is the climb's
-- that finds the membership, bounded by 32 links as every walk of the parent chain is, so a cycle
-- brings the climb back to an issue whose project the chain already holds.
--
-- `priority_members_recompute`, the table's one writer of rows, writes the chain with each row it
-- inserts, from the issues as it reads them under the table's advisory lock: its climb carries the
-- projects of the issues it has climbed, and each row takes those of the climb up to the nearest
-- issue that states the row's priority. A row written before this migration holds its chain null
-- until the fill whose progress row 20261218171511 creates writes it, and the priorities read walks
-- until that fill has recorded itself done (api/priority_queries.go, priorityMembersChainFilled).
-- The listing's `?advances=` (api/issue_queries.go) and a priority's page (api/priority_page.go)
-- read the table with no such gate, so until that fill is done a policy that reads the chain would
-- hide from them each row it has not reached.
--
-- A move of an issue to another project changes the chain of every row of its subtree and fires
-- no trigger that recomputes it, so `issues_priority_members_project`, the function of
-- 20261218171510's deferred trigger on an update of `project_key`, recomputes the moved issue's
-- subtree, as a reparent's trigger does. No route moves an issue to another project
-- (api/project_scope.go); only SQL does.
--
-- Every function that keeps the table runs as its owner, with its search_path pinned to
-- pg_catalog, public: the recompute and the project trigger's function as this migration creates
-- them, and the others through `alter function`, which leaves each body as it stands, each of them
-- naming every table with its schema already. A writer whose session's row security shows it some
-- projects alone then still reads every issue and tuple the membership is computed from and
-- writes every row of it, and no setting of the writer's session changes what a name in a body
-- names. `events_session_title` and `issue_resolved_recompute` take the table's lock and keep
-- other tables, and stay as they are.
--
-- The release before names its own columns of `priority_members` in every statement it sends and
-- writes no row of it, so it serves beside the column. A rollback to it leaves the column, the
-- bodies and the rights, and its writes still fire the triggers, which keep the chains.
--
-- Locks: the `alter table` adds a nullable column with no default, which writes the catalog alone
-- and reads and rewrites no row, and the rest are `create function` and `alter function` of a
-- function's rights and settings, which write pg_proc alone. It holds `priority_members` ACCESS
-- EXCLUSIVE for the catalog write alone, under a 500ms `lock_timeout` shorter than
-- `deadlock_timeout`, and locks no other existing table: a write of `issues` or `priority_tuples`
-- reaches `priority_members` only at its commit, after the locks of its own table, so a migration
-- that also locked `issues` would wait for a writer that waits for it. The project trigger and its
-- twin are therefore 20261218171510's, a migration of its own.
set local lock_timeout = '500ms';

alter table public.priority_members add column chain_projects text[];

-- priority_members_recompute is 20261206095642's, with its climb carrying the projects of the
-- issues it climbs and the insert taking each row's chain from the climb's step at the nearest
-- issue that states the row's priority: the membership it computes and the values it copies are
-- the same, read the same way under the same lock, which it takes exclusive.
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
  -- one at each depth, and matches the walk's 32-link depth bound (depth 0 = own, depth 1..32 =
  -- inherited). Each step reads the issue it climbs to, whose parent is the next step's and whose
  -- project ends the step's projects: the projects of the issues from the target up to that issue,
  -- in climb order. Each pair of a priority and a target (pairs) takes own and inherited from every
  -- step at an issue that states the priority, and the depth of the nearest such step; its chain is
  -- the projects of the target's one step at that depth, distinct and in byte order.
  with recursive above (issue_key, ancestor_key, ancestor_parent, depth, projects) as (
    select i.key, i.key, i.parent_key, 0, array[i.project_key]
    from public.issues i
    where i.key = any(v_targets)
    union all
    select a.issue_key, i.key, i.parent_key, a.depth + 1, a.projects || i.project_key
    from above a
    join public.issues i on i.key = a.ancestor_parent
    where a.depth < 32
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
  ),
  pairs as materialized (
    select s.priority_id, a.issue_key,
           bool_or(a.depth = 0) as own,
           bool_or(a.depth > 0) as inherited,
           min(a.depth) as nearest
    from above a
    join seeds s on s.issue_key = a.ancestor_key
    group by 1, 2
  )
  insert into public.priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
                                       last_seq, last_event_at, last_event_at_seq, rank, created_at, chain_projects)
  select p.priority_id,
         p.issue_key,
         p.own,
         p.inherited,
         i.project_key,
         i.status,
         i.closed_at,
         i.claimed_by is not null as claimed,
         i.last_seq,
         i.last_event_at,
         i.last_event_at_seq,
         i.rank,
         i.created_at,
         array(select distinct x collate "C" from unnest(a.projects) as x order by 1) as chain_projects
  from pairs p
  join above a on a.issue_key = p.issue_key and a.depth = p.nearest
  join public.issues i on i.key = p.issue_key;
end $$;

-- issues_priority_members_project recomputes, after an update that moved an issue to another
-- project, every priority of the issue's subtree, whose chains all pass through the moved issue,
-- under the table's lock, which the recompute takes exclusive.
create or replace function public.issues_priority_members_project() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  perform public.priority_members_recompute(array[new.key], null, true);
  return null;
end $$;

-- The other functions that keep the table, each with the body it has.
alter function public.priority_members_lock() security definer set search_path = pg_catalog, public;
alter function public.priority_members_lock_shared() security definer set search_path = pg_catalog, public;
alter function public.priority_members_trigger_lock(text, boolean) security definer set search_path = pg_catalog, public;
alter function public.priority_members_mark_exclusive() security definer set search_path = pg_catalog, public;
alter function public.issues_priority_members_recompute() security definer set search_path = pg_catalog, public;
alter function public.priority_tuples_priority_members_recompute() security definer set search_path = pg_catalog, public;
alter function public.issues_priority_members_delete() security definer set search_path = pg_catalog, public;
alter function public.issues_priority_members_fields() security definer set search_path = pg_catalog, public;
alter function public.issues_priority_members_pair() security definer set search_path = pg_catalog, public;
alter function public.issues_priority_members_rank() security definer set search_path = pg_catalog, public;
