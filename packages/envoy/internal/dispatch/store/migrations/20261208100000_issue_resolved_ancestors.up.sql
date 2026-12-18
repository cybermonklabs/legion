-- 20261208100000_issue_resolved_ancestors.up.sql — the nearest-first chain above each issue,
-- stored beside its other resolved values, and the same-signature recompute that writes it.
--
-- A row stored before this migration keeps ancestors null until the dedicated boot fill writes
-- it (store.FillIssueResolvedAncestors, progress migration 20261208100001). Null means unknown,
-- never the empty chain of a root. No migration rewrites existing issue_resolved rows.
--
-- resolved_chain now climbs to the root or to 32 links regardless of its resolution flags.
-- Each flag remains the previous row's flag and its old step condition: above the old stop all
-- three are false and stay false, so no additional row feeds a repository, priority or component
-- answer. Ancestors alone reads every row above depth zero, ordered by depth. The existing
-- triggers and lock order stay unchanged; a reparent already recomputes the whole subtree.
--
-- The previous build names its own columns of issue_resolved and calls this same signature, so
-- it serves beside the new column and its writes keep ancestry too. A rollback leaves the column,
-- function and progress row in place; a later roll forward resumes the ancestry fill's cursor.
--
-- Locks and pre-deploy census: adding a nullable column with no default writes only the catalog,
-- reading and rewriting no row. CREATE OR REPLACE FUNCTION locks no existing table. The census
-- exempts these catalog-only statements from pgmigrate.CensusTableLimit. ACCESS EXCLUSIVE on
-- issue_resolved is held only for the catalog write, under a 500ms lock_timeout shorter than
-- deadlock_timeout; no other existing table is locked. In particular no lock on issues is held
-- while waiting for issue_resolved, which an issue write reaches later. The separate progress
-- migration commits after this replacement and touches only its own new table.
set local lock_timeout = '500ms';

alter table issue_resolved add column ancestors text[];

create or replace function issue_resolved_recompute(
  p_root_keys text[],
  p_include_descendants boolean default true
) returns void language plpgsql as $$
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

  perform public.priority_members_lock();

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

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

  -- The resolution flags keep their old rules; ancestry needs the rows above the old stop too.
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
    where c.depth < 32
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
           max(c.key) filter (where c.priority_open and c.priority is not null and c.depth > 0) as priority_source,
           coalesce(array_agg(c.key order by c.depth) filter (where c.depth > 0), '{}'::text[]) as ancestors
    from resolved_chain c
    group by c.start
  )
  insert into public.issue_resolved (issue_key, repo, repo_too_deep, priority, priority_source, component_owner, ancestors)
  select r.start, r.repo, r.repo_too_deep, r.priority, r.priority_source, o.owner_key, r.ancestors
  from resolved r
  left join owners o on o.start = r.start
  on conflict (issue_key) do update set
    repo = excluded.repo,
    repo_too_deep = excluded.repo_too_deep,
    priority = excluded.priority,
    priority_source = excluded.priority_source,
    component_owner = excluded.component_owner,
    ancestors = excluded.ancestors
  where (issue_resolved.repo, issue_resolved.repo_too_deep, issue_resolved.priority,
         issue_resolved.priority_source, issue_resolved.component_owner, issue_resolved.ancestors)
        is distinct from
        (excluded.repo, excluded.repo_too_deep, excluded.priority,
         excluded.priority_source, excluded.component_owner, excluded.ancestors);
end $$;
