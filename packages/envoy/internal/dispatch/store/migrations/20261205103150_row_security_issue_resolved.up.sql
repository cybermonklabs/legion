-- 20261205103150_row_security_issue_resolved.up.sql — row security on main's stored projection of
-- what each issue resolves by its parent chain (20261205103100): issue_resolved takes the policy
-- of the issue it names (class I), and the three functions that write it, issue_resolved_recompute
-- (20261205103100) and the functions of the deferred triggers on issues (issues_issue_resolved,
-- 20261205103100) and on issue_components (issue_components_issue_resolved, 20261205103101), run
-- as their owner.
--
-- Class I: a row of issue_resolved says what its issue resolves by the walks up its chain, its
-- repository, its priority and the issue that priority comes from, and the owner of its component
-- attachment, content of that issue's project, so it passes where the issue it names passes the
-- project rule (dispatch_issue_visible), as issue_sessions does (20261204124955). The table gets
-- row security, not forced, and one policy named viewer, for all commands and to public, whose
-- USING and WITH CHECK are the same three arms: the statement does not run as the request role
-- (dispatch_request_role), or the viewer is open while no project is private (the R5 fast path), or
-- the issue the row names passes dispatch_issue_visible. Only dispatch_app meets the third arm. So
-- a request reads no row of an issue its viewer does not see. The priority walk climbs into any
-- project, so a row of an issue the viewer sees can still hold a priority, and the issue it comes
-- from, from an issue above it in a project that viewer does not see, which the walk under that
-- viewer leaves out: so the listings read issue_resolved only where they read priority_members, on
-- the fast path (api's listingSource and readsPriorityMembers), and walk each row's chain under the
-- viewer otherwise, as at a cut. The table's owner bypasses row security, which is not forced, so
-- the migrations, the system pool (the boot's fill, store.FillIssueResolved, and its record's read)
-- and the release before this one, which run as the owner, read and write every row as before, and
-- every other role (the read login) passes the first arm. The policy names no role, so it is made
-- before dispatch_app exists. issue_resolved_fill (20261205103102), the fill's one progress row,
-- which only the fill and the listings' read of its record touch, both on the system pool, holds no
-- content of a project and stays class N. store.RowSecurityClasses names each table's class and
-- reason, and store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- The three functions: the deferred constraint triggers on issues (issues_issue_resolved_insert,
-- issues_issue_resolved_update) and on issue_components (issue_components_issue_resolved,
-- issue_components_issue_resolved_moved) run issues_issue_resolved and
-- issue_components_issue_resolved at the commit of each write that fires them, a request's write
-- among them, which runs as the request role under row security, and each calls
-- issue_resolved_recompute for the issue the written row names. As its invoker, the recompute's
-- walk down the subtree and its climb along issues.parent_key read issues, and its owners read
-- issue_components, under the writer's row security, so for a writer who does not see an issue
-- above the written one, or below it, it stored a row of the issues it reached without what that
-- issue gives (a priority and its source from a parent in a hidden project), and wrote no row of a
-- hidden issue whose climb the write changed: a stored row wrong for every reader. So each is
-- replaced as security definer, with search_path pinned to pg_catalog, public, as the other
-- owner-run functions of this release are (20261128165628_row_security_functions): the recompute
-- reads every issue and every attachment as the owner and writes only issue_resolved, which its
-- owner writes past the policy, and each trigger function only calls it with the keys of the row
-- its trigger fired for, which the writer was allowed to write. The signatures, the defaults and
-- the bodies, which name each table and function by its schema, are the ones they replace, and the
-- triggers stay as they are, so the triggers and store.FillIssueResolved call them as before. Each
-- returns nothing to its caller, so the caller learns nothing it cannot read. store's
-- TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and store's
-- TestARequestWriteKeepsTheIssueResolvedRowsOfAParentItDoesNotSee writes, as the request role,
-- issues under a parent whose project the writer does not see.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on issue_resolved for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row. CREATE OR REPLACE FUNCTION writes the
-- function's row of pg_proc alone. So the census admits the migration at any table size
-- (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the census answers
-- 0. Rollback is an image rollback: the release before this one runs as the owner and meets no
-- policy, and its writes fire the triggers, for which the functions write the rows they wrote
-- before.
--
-- It names no role, so it comes before 20261205103200_dispatch_app_role.

alter table public.issue_resolved enable row level security;
create policy viewer on public.issue_resolved for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(issue_resolved.issue_key))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(issue_resolved.issue_key));

create or replace function public.issue_resolved_recompute(
  p_root_keys text[],
  p_include_descendants boolean default true
) returns void language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  v_isolation text;
  v_targets text[];
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'issue_resolved_recompute requires READ COMMITTED isolation (got %): under a fixed snapshot its reads would miss a concurrent write committed while waiting on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  -- Serialize every writer of issue_resolved and priority_members (both tables' triggers and fill
  -- batches) before any read, so each recompute reads a state strictly after every writer that
  -- held this lock before it.
  perform public.priority_members_lock();

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

  -- The issues whose climb can read what the write changed: each root and each issue up to 32
  -- links below it, the farthest any walk climbs. The depth bounds the descent through a cycle.
  if p_include_descendants then
    with recursive subtree_walk (key, depth) as (
      select i.key, 0
      from public.issues i
      where i.key = any(p_root_keys)
      union all
      select c.key, s.depth + 1
      from subtree_walk s
      join public.issues c on c.parent_key = s.key
      where s.depth < 32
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

  -- One climb of every target's chain, refs.IssueChainTerm's: each row an issue of a target's
  -- chain, its depth, and the three flags that say which walk makes it, each its walk's step
  -- carried one link up (refs.IssueParentInProject, issueRowNoRepo, issueRowNoPriority). Each
  -- answer reads the rows its flag keeps, as refs.IssueRepoTermsOn, refs.IssuePriorityTermsOn and
  -- api's issueComponentsTermsOn read them; one row per depth per target, so the nearest owner is
  -- the one of least depth. A row's flags are each the row below's flag and its step, and repo_open
  -- implies in_project, so a parent can hold a flag only where its child is in_project or is
  -- priority_open with no priority of its own: the climb stops above any other row, whose parents
  -- would hold no flag and so feed no answer. refs.IssueChainTerm climbs on, since the listing's
  -- `advances` read every issue above.
  with recursive resolved_chain (start, key, parent_key, project_key, priority, repo, in_project, repo_open, priority_open, depth) as (
    select i.key, i.key, i.parent_key, i.project_key, i.priority, i.repo, true, true, true, 0
    from public.issues i
    where i.key = any(v_targets)
    union all
    select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
           c.in_project and p.project_key = c.project_key,
           c.repo_open and c.repo is null and p.project_key = c.project_key,
           c.priority_open and c.priority is null,
           c.depth + 1
    from resolved_chain c
    join public.issues p on p.key = c.parent_key
    where c.depth < 32 and (c.in_project or (c.priority_open and c.priority is null))
  ),
  owners as (
    select distinct on (c.start) c.start, c.key as owner_key
    from resolved_chain c
    join public.issue_components ic on ic.issue_key = c.key
    where c.in_project
    order by c.start, c.depth
  ),
  resolved as (
    select c.start,
           max(c.repo) filter (where c.repo_open) as repo,
           coalesce(bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) filter (where c.repo_open), false) as repo_too_deep,
           max(c.priority) filter (where c.priority_open and c.priority is not null) as priority,
           max(c.key) filter (where c.priority_open and c.priority is not null and c.depth > 0) as priority_source
    from resolved_chain c
    group by c.start
  )
  insert into public.issue_resolved (issue_key, repo, repo_too_deep, priority, priority_source, component_owner)
  select r.start, r.repo, r.repo_too_deep, r.priority, r.priority_source, o.owner_key
  from resolved r
  left join owners o on o.start = r.start
  on conflict (issue_key) do update set
    repo = excluded.repo,
    repo_too_deep = excluded.repo_too_deep,
    priority = excluded.priority,
    priority_source = excluded.priority_source,
    component_owner = excluded.component_owner
  where (issue_resolved.repo, issue_resolved.repo_too_deep, issue_resolved.priority,
         issue_resolved.priority_source, issue_resolved.component_owner)
        is distinct from
        (excluded.repo, excluded.repo_too_deep, excluded.priority,
         excluded.priority_source, excluded.component_owner);
end $$;

create or replace function public.issues_issue_resolved() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  perform public.issue_resolved_recompute(array[new.key], tg_op = 'UPDATE');
  return null;
end $$;

create or replace function public.issue_components_issue_resolved() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  if tg_op = 'INSERT' then
    perform public.issue_resolved_recompute(array[new.issue_key], true);
  elsif tg_op = 'DELETE' then
    perform public.issue_resolved_recompute(array[old.issue_key], true);
  else
    perform public.issue_resolved_recompute(array[old.issue_key, new.issue_key], true);
  end if;
  return null;
end $$;
