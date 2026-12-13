-- Only Dispatch's transaction-local upkeep signal permits a climb. Ordinary row values cannot
-- select this path, and a caller-supplied copy is never an authority for a project's visibility.
set local lock_timeout = '500ms';

alter table public.priority_members add column rule_projects text[];

create function public.priority_members_chain_projects(p_priority_id text, p_issue_key text) returns text[]
language sql stable security invoker set search_path = pg_catalog, public as $$
    with recursive chain as (
        select i.key, i.parent_key, i.project_key, 0 as depth
        from public.issues i where i.key = p_issue_key
        union all
        select i.key, i.parent_key, i.project_key, c.depth + 1
        from chain c join public.issues i on i.key = c.parent_key
        where c.depth < 32
    ), nearest as (
        select min(c.depth) as depth
        from chain c
        where (select t.asserted from public.priority_tuples t
               where t.from_kind = 'issue' and t.from_id = c.key and t.kind = 'advances'
                 and t.to_kind = 'priority' and t.to_id = p_priority_id
               order by t.seq desc limit 1)
    )
    select array_agg(distinct c.project_key collate "C" order by c.project_key collate "C")
    from chain c, nearest n where c.depth <= n.depth;
$$;

create function public.priority_members_copy() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
    if current_setting('dispatch.priority_member_upkeep', true) = 'on' then
        new.rule_projects := public.priority_members_chain_projects(new.priority_id, new.issue_key);
    elsif tg_op = 'INSERT' then
        new.rule_projects := null;
    else
        new.rule_projects := old.rule_projects;
    end if;
    return new;
end $$;

create function public.priority_members_copy_key() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
    if current_setting('dispatch.priority_member_upkeep', true) = 'on' then
        return new;
    end if;
    if tg_argv[0] = 'issue' then
        if not public.priority_members_key_same(old.issue_key, new.issue_key) then
            new.rule_projects := null;
        end if;
    elsif not public.priority_members_key_same(old.priority_id, new.priority_id) then
        new.rule_projects := null;
    end if;
    return new;
end $$;

create function public.priority_members_owed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan as $$
begin
    if current_setting('dispatch.priority_member_upkeep', true) = 'on' then
        return null;
    end if;
    if tg_op = 'UPDATE' then
        perform public.priority_members_owe(old.issue_key);
    end if;
    perform public.priority_members_owe(new.issue_key);
    return null;
end $$;

create trigger priority_members_copy before insert or update on public.priority_members
    for each row execute function public.priority_members_copy();
create trigger priority_members_copy_issue before update of issue_key on public.priority_members
    for each row execute function public.priority_members_copy_key('issue');
create trigger priority_members_copy_priority before update of priority_id on public.priority_members
    for each row execute function public.priority_members_copy_key('priority');
create trigger priority_members_owed_insert after insert on public.priority_members
    for each row execute function public.priority_members_owed();
create trigger priority_members_owed_issue after update of issue_key on public.priority_members
    for each row when (not public.priority_members_key_same(old.issue_key, new.issue_key))
    execute function public.priority_members_owed();
create trigger priority_members_owed_priority after update of priority_id on public.priority_members
    for each row when (not public.priority_members_key_same(old.priority_id, new.priority_id))
    execute function public.priority_members_owed();

create or replace function public.priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql security definer set search_path = pg_catalog, public as $$
declare
  v_targets text[];
  v_upkeep text;
begin
  perform public.priority_members_trigger_lock('priority_members_recompute', true);

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

  perform public.priority_members_owe(k) from unnest(p_root_keys) as root(k);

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

  v_upkeep := current_setting('dispatch.priority_member_upkeep', true);
  perform set_config('dispatch.priority_member_upkeep', 'on', true);

  if p_priority_id is not null then
    delete from public.priority_members
    where priority_id = p_priority_id
      and issue_key = any(v_targets);
  else
    delete from public.priority_members
    where issue_key = any(v_targets);
  end if;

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

  perform set_config('dispatch.priority_member_upkeep', coalesce(v_upkeep, ''), true);
end $$;
