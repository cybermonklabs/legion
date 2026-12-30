-- replaces: 20261203101732_priority_members.up.sql sha256:82d269c1695ce4f5b990b10c435be8a446c70bfe83ce0f4f2478126722237273
-- replaces: 20261203101732_priority_members.up.sql sha256:90ba7fa92bbdc0d8022340fe24932cc63ca116f62ad6a077b93b7c02383eeb11
-- replaces: 20261203101732_priority_members.up.sql sha256:f82b80ad2566e8c65e4ade35025b7d8a9f7e49d68f1bb2cd07bab7e1f788a945
-- replaces: 20261203101732_priority_members.up.sql sha256:d6eeb60f58d415a5f99ae468f78badd16ade9fb4d47ca74f7cbdfd5455526833
-- replaces: 20261203101732_priority_members.up.sql sha256:d4847b8f5adf9c9fdd16fc485838deeda4cdd34613f86f2f684f3fda9c7c564b
-- replaces: 20261203101732_priority_members.up.sql sha256:86e11f1ab9bc2b5b2d3c7110b2a92da24a12eccd735c2af0f242d408cdd53762
-- replaces: 20261203101732_priority_members.up.sql sha256:98164d62d260f95be49358089105b867c17b33b0fc039225ed5106b6ead27c21
set local lock_timeout = '500ms';

create table priority_members (
  priority_id text not null,
  issue_key text not null,
  own boolean not null,
  inherited boolean not null,
  primary key (priority_id, issue_key),
  check (own or inherited)
);

create index priority_members_issue on priority_members (issue_key);

-- priority_members_lock takes the one transaction-scoped advisory lock every writer of
-- `priority_members` takes before it reads a source row: each recompute below, and each batch of
-- the boot fill (store.FillPriorityMembers) before it reads its cursor. The key is spelled here
-- alone, so the two cannot come to take different locks.
create or replace function priority_members_lock() returns void language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);
end $$;

-- priority_members_recompute refreshes `priority_members` for `p_root_keys` (and, when
-- `p_include_descendants` is true, their descendants up to 32 links down `issues.parent_key`),
-- narrowed to `p_priority_id` when non-null or across all priorities when null.
--
-- It must run under READ COMMITTED and takes the single advisory transaction lock before reading
-- any source row. Both the deferred triggers and the batched boot fill call this function so one
-- SQL definition defines membership everywhere.
create or replace function priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql as $$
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

create or replace function issues_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.key], null, true);
  return null;
end $$;

create constraint trigger issues_priority_members_insert
  after insert on issues
  deferrable initially deferred
  for each row
  when (new.parent_key is not null)
  execute function issues_priority_members_recompute();

create constraint trigger issues_priority_members_parent
  after update of parent_key on issues
  deferrable initially deferred
  for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function issues_priority_members_recompute();
