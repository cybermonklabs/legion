-- replaces: 20261205103100_issue_resolved.up.sql sha256:cddee5ef51515bb7532bb7fa976fb293825c84d90392faa22d560ac62dabaf36
-- replaces: 20261205103100_issue_resolved.up.sql sha256:c9c322178fc99764936da9f413ae72400a056b0bf0e631b5e792fa43c4f84139
-- replaces: 20261205103100_issue_resolved.up.sql sha256:fa87d0966a5cfac4b78d8698d577eec84be93fd6e72b3ba789fcf1224e29c7b1
-- replaces: 20261205103100_issue_resolved.up.sql sha256:cfa6eec443bec29711a1f133448de4224d03d95675f77d40315c9c4c06f4bc06
-- replaces: 20261205103100_issue_resolved.up.sql sha256:1587a59782e6eac9d2bbb622eb63f223430c44709e0f6deb1b9ad95d93a2b5a8
-- replaces: 20261205103100_issue_resolved.up.sql sha256:ed6932b927a4849ac97b34ffb129dbc5725e5b788c5673d086cb3f98462cf3fb
set local lock_timeout = '500ms';

create table issue_resolved (
  issue_key text primary key references issues (key) on delete cascade,
  repo text,
  repo_too_deep boolean not null,
  priority smallint,
  priority_source text,
  component_owner text
);

-- issue_resolved_recompute refreshes the row of each of `p_root_keys` and, when
-- `p_include_descendants` is true, of each issue up to 32 links below them along
-- `issues.parent_key`, from the walks up their chains. A key no issue holds writes nothing.
--
-- It must run under READ COMMITTED and takes priority_members_lock before reading any source row.
-- Both the deferred triggers and the batched boot fill call this function, so one SQL definition
-- defines the rows everywhere. A row it would write unchanged it leaves as it is, so a recompute
-- that moves nothing leaves no dead row behind.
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

-- issues_issue_resolved recomputes the written issue alone after an insert, since every issue a
-- transaction inserts is recomputed at its commit by its own row's trigger and an issue moved under
-- a new one fires the update trigger, and the issue and its subtree after an update.
create or replace function issues_issue_resolved() returns trigger language plpgsql as $$
begin
  perform public.issue_resolved_recompute(array[new.key], tg_op = 'UPDATE');
  return null;
end $$;

create constraint trigger issues_issue_resolved_insert
  after insert on issues
  deferrable initially deferred
  for each row
  execute function issues_issue_resolved();

create constraint trigger issues_issue_resolved_update
  after update of parent_key, project_key, priority, repo on issues
  deferrable initially deferred
  for each row
  when (old.parent_key is distinct from new.parent_key
     or old.project_key is distinct from new.project_key
     or old.priority is distinct from new.priority
     or old.repo is distinct from new.repo)
  execute function issues_issue_resolved();
