-- The swap installs these statements only after the old tables and graph tables agree.
-- Copied historical tuples must not run the current-membership triggers before that point.
-- The recompute retains the stored fields and ordering of the latest priority_members migration.
create or replace function priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql as $$
declare
  v_targets text[];
begin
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
    where priority_id = p_priority_id and issue_key = any(v_targets);
  else
    delete from public.priority_members where issue_key = any(v_targets);
  end if;
  with recursive above (issue_key, ancestor_key, depth) as (
    select t.key, t.key, 0 from unnest(v_targets) as t(key)
    union all
    select a.issue_key, i.parent_key, a.depth + 1
    from above a
    join public.issues i on i.key = a.ancestor_key
    where i.parent_key is not null and a.depth < 32
  ), ancestors as materialized (
    select distinct ancestor_key from above
  ), seeds as materialized (
    select newest.from_id as issue_key, newest.to_id as priority_id
    from (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
        and t.from_id in (select ancestor_key from ancestors)
        and (p_priority_id is null or t.to_id = p_priority_id)
      order by t.from_id, t.to_id, t.seq desc
    ) newest
    where newest.asserted
  )
  insert into public.priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
                                       last_seq, last_event_at, last_event_at_seq, rank, created_at)
  select s.priority_id, a.issue_key, bool_or(a.depth = 0), bool_or(a.depth > 0),
         i.project_key, i.status, i.closed_at, i.claimed_by is not null,
         i.last_seq, i.last_event_at, i.last_event_at_seq, i.rank, i.created_at
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  join public.issues i on i.key = a.issue_key
  group by s.priority_id, a.issue_key, i.key;
end $$;

create function graph_tuples_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.from_id], new.to_id, true);
  return null;
end $$;

create constraint trigger graph_tuples_priority_members
  after insert on graph_tuples
  deferrable initially deferred
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function graph_tuples_priority_members_recompute();

create trigger graph_tuples_priority_members_exclusive
  after insert on graph_tuples
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_members_mark_exclusive();

drop function priority_tuples_priority_members_recompute();
