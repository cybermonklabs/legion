-- 20270102050000_marked_writes_share_the_priority_members_key.up.sql
--
-- A graph write that holds the locks of its issue trees marks its transaction (dispatch.dependency_locks), and takes the
-- key of priority_members and issue_resolved shared. So writes on unrelated trees compute those rows side by side. Each
-- other transaction keeps today's modes: a recompute takes the key exclusive, and so waits for each marked write.
--
-- The marker is 'created' for a create, which adds its issue to a tree that it holds shared, and 'tree' for each other
-- write, which holds the trees that it changes exclusive. The recomputes do not trust it: dependency_trees_hold tries the
-- lock of each tree that they read, in the mode that the marker promises, and a write that missed one ends with 40001,
-- stores nothing and runs again. It tries and never waits, since it takes them after the key and a write's own rounds
-- (treelocks.Lock) take them before it.

set local lock_timeout = '3s';

create function public.dependency_trees_hold(p_issue_keys text[], p_former_root text default null) returns void
    language plpgsql security definer
    set search_path to 'pg_catalog', 'public', 'pg_temp'
    as $$
declare
  v_marker text := pg_catalog.current_setting('dispatch.dependency_locks', true);
  v_roots text[];
  v_before text[];
  v_root text;
  v_held boolean;
begin
  if v_marker is null or v_marker not in ('tree', 'created') then
    return;
  end if;
  perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  for v_reading in 1..2 loop
    with recursive up (at, above) as (
      select i.key, i.parent_key from public.issues i where i.key = any(p_issue_keys)
      union
      select parent.key, parent.parent_key from up join public.issues parent on parent.key = up.above
    )
    select coalesce(pg_catalog.array_agg(up.at order by up.at), '{}') into v_roots from up where up.above is null;
    if v_reading = 2 then
      if v_roots is distinct from v_before then
        raise exception 'the issue trees % of a write changed to % while it took them', v_before, v_roots
          using errcode = 'serialization_failure';
      end if;
      return;
    end if;
    v_before := v_roots;
    foreach v_root in array pg_catalog.array_remove(v_roots || p_former_root, null) loop
      if v_marker = 'tree' then
        v_held := pg_catalog.pg_try_advisory_xact_lock(x'54524545'::int, pg_catalog.hashtext(v_root));
      else
        v_held := pg_catalog.pg_try_advisory_xact_lock_shared(x'54524545'::int, pg_catalog.hashtext(v_root));
      end if;
      if not v_held then
        raise exception 'a write does not hold the tree of %, which another write holds', v_root
          using errcode = 'serialization_failure';
      end if;
    end loop;
  end loop;
end $$;

revoke all on function public.dependency_trees_hold(text[], text) from public;
grant execute on function public.dependency_trees_hold(text[], text) to dispatch_app;

create or replace function public.priority_members_lock() RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if pg_catalog.current_setting('dispatch.dependency_locks', true) in ('tree', 'created') then
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  else
    perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);
  end if;
end $$;

create or replace function public.priority_members_recompute(p_root_keys text[], p_priority_id text DEFAULT NULL::text, p_include_descendants boolean DEFAULT true) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
declare
  v_targets text[];
begin
  -- The key orders this recompute after each writer that holds no tree lock, and the trees order it
  -- after each that does: every read below sees all that they committed.
  perform public.priority_members_trigger_lock('priority_members_recompute', true);
  perform public.dependency_trees_hold(p_root_keys);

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

  -- A writer of a target's stored fields holds its issues row and waits for no tree. One in flight
  -- would copy its fields onto the rows that this deletes, so a marked write runs again. It does not
  -- wait for the row: that writer can wait for the key, which this transaction holds.
  if pg_catalog.current_setting('dispatch.dependency_locks', true) in ('tree', 'created') then
    begin
      perform from public.issues where key = any(v_targets) order by key for share nowait;
    exception when lock_not_available then
      raise exception 'priority_members_recompute: another write holds the row of an issue whose members it computes'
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
    from ancestors anc
    cross join lateral (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue'
        and t.kind = 'advances'
        and t.to_kind = 'priority'
        and t.from_id = anc.ancestor_key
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

create or replace function public.issue_resolved_recompute(p_root_keys text[], p_include_descendants boolean DEFAULT true) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

  -- The key orders this recompute after each writer that holds no tree lock, and the trees order it
  -- after each that does: every read below sees all that they committed.
  perform public.priority_members_lock();
  perform public.dependency_trees_hold(p_root_keys);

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

create or replace function public.issues_priority_members_recompute() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if tg_op = 'UPDATE' then
    perform public.dependency_trees_hold(array[old.parent_key], case when old.parent_key is null then old.key end);
  end if;
  perform public.priority_members_recompute(array[new.key], null, true);
  return null;
end $$;

create or replace function public.issues_issue_resolved() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
begin
  if tg_op = 'UPDATE' and old.parent_key is distinct from new.parent_key then
    perform public.dependency_trees_hold(array[old.parent_key], case when old.parent_key is null then old.key end);
  end if;
  perform public.issue_resolved_recompute(array[new.key], tg_op = 'UPDATE');
  return null;
end $$;
