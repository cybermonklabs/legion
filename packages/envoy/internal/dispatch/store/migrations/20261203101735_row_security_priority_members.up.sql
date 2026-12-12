-- 20261203101735_row_security_priority_members.up.sql — row security on main's stored priority
-- membership (20261203101732): priority_members takes the fast-path policy (class FP), and
-- priority_members_recompute, the table's one writer, runs as its owner.
--
-- Class FP: priority_members holds one row for each priority and each issue the `advances` walk
-- reaches, computed as the owner over every issue. A visible issue that takes a priority only
-- through an issue above it the viewer does not see (a public child of a private parent, or a
-- private issue between two public ones) is no member in the walk that viewer reads, which reads
-- only the issues and tuples it sees, while priority_members holds that pair; a policy on the
-- member's own issue would show it and tell the viewer that a hidden issue advances the priority.
-- So the priorities read (api's readPriorities) reads priority_members only on the fast path, an
-- open viewer while no project is private, and walks the issues otherwise, as at a cut. The table
-- gets row security, not forced, and one policy named viewer, for all commands and to public,
-- whose USING and WITH CHECK are the same two arms: the statement does not run as the request role
-- (dispatch_request_role), or the viewer is open while no project is private (the fast path).
-- While a project is private, no request reads a row of it, so any reader nobody listed fails
-- closed. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool, the boot fill (store.FillPriorityMembers) and the release before this one, which
-- run as the owner, read and write every row as before, and every other role (the read login)
-- passes the first arm. priority_members_fill (20261203101734), the fill's one progress row, holds
-- no content of a project and stays class N. The fill and the progress-record reads that the
-- priorities read and issue listings make (api's priorityMembersFilled) run as the server's own
-- work on the system pool. store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- priority_members_recompute is what the deferred constraint triggers on issues
-- (issues_priority_members_recompute, 20261203101732) and on priority_tuples
-- (priority_tuples_priority_members_recompute, 20261203101733) call at the commit of each write
-- that fires them, a request's write among them, which runs as the request role under row
-- security. As its invoker, its walk down the subtree and its climb along issues.parent_key read
-- issues under row security, and its seeds read priority_tuples under row security, so for a
-- writer who does not see an ancestor issue it deleted the target's rows and wrote them back
-- without the membership that ancestor gives: a stored membership wrong for every reader. So the
-- function is replaced as security definer, with search_path pinned to pg_catalog, public, as the
-- other owner-run functions of this release are (20261128165628_row_security_functions): it reads
-- every issue and every tuple as the owner and writes only priority_members, which its owner
-- writes past the policy. The body, the signature and the defaults are the ones it replaces, each
-- table named by its schema, so the triggers and store.FillPriorityMembers call it as before. It
-- returns nothing to its caller, so the caller learns nothing it cannot read. priority_members_lock
-- and the two trigger functions still run as their invokers: the first takes an advisory lock
-- alone, and each of the other two only calls this function. store's
-- TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and store's
-- TestARequestWriteKeepsThePriorityMembershipOfAnAncestorItDoesNotSee writes, as the request role,
-- an issue under a parent whose ancestor the writer does not see.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on priority_members for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row. CREATE OR REPLACE FUNCTION writes the
-- function's row of pg_proc alone. No row is read, rewritten or refused.
-- Rollback is an image rollback: the release before this one runs as the owner and meets no
-- policy, and its writes fire the triggers, for which the function writes the rows it wrote
-- before.
--
-- It names no role, so it comes before 20261211150005_dispatch_app_role.

alter table public.priority_members enable row level security;
create policy viewer on public.priority_members for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private()))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private()));

create or replace function public.priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  v_isolation text;
  v_targets text[];
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'priority_members_recompute requires READ COMMITTED isolation (got %): under a fixed snapshot its reads would miss a concurrent write committed while waiting on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  -- Serialize all writers of priority_members (triggers and fill batches) before any read so each
  -- recompute reads a state strictly after every writer that held this lock before it.
  perform public.priority_members_lock();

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
  insert into public.priority_members (priority_id, issue_key, own, inherited)
  select s.priority_id,
         a.issue_key,
         bool_or(a.depth = 0) as own,
         bool_or(a.depth > 0) as inherited
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  group by s.priority_id, a.issue_key;
end $$;
