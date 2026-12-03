-- 20261203101732_priority_members.up.sql — the stored projection of `advances` priority
-- membership (INFRA-5791, shared by INFRA-5609) and the deferred constraint triggers that keep it
-- equal to its two sources (`priority_tuples` and `issues.parent_key`).
--
-- Today both the priorities read (api/priority_queries.go) and the issue list's `advances` filter
-- (api/issue_queries.go) walk the issue parent tree from every asserted `advances` tuple on every
-- request. `priority_members` stores the materialized result of that walk, one row per
-- (priority_id, issue_key) where the issue exists in `issues` and either states the priority itself
-- (`own`) or inherits it from an ancestor 1..32 links above it along `issues.parent_key`
-- (`inherited`). A row exists if and only if `own or inherited`.
--
-- Live and gone priorities are both kept here: reads join `priority_nodes` where `state = 'live'`
-- as they do today, so restoring a priority needs no recompute and deleting one touches no row
-- here. No foreign key is declared to `issues` or `priority_nodes`: a `references` clause would
-- make the pre-deploy census size those tables and would lock them on every projection write.
--
-- Only triggers on the two sources write this table (R21: no Go writer, no reconcile script):
--   - `priority_tuples`: after insert of an `advances` fact (`from_kind = 'issue'`,
--     `kind = 'advances'`, `to_kind = 'priority'`), recompute that priority for the stating
--     issue's subtree.
--   - `issues`: after insert with a non-null `parent_key`, and after update of `parent_key` when
--     `old.parent_key is distinct from new.parent_key`, recompute every priority for the moved
--     issue's subtree. An event append's update of `issues` does not name `parent_key`, so the
--     hot write path fires no trigger and pays nothing.
--
-- Concurrency: two transactions can each change a source the other's recompute reads (a reparent
-- of Y under X beside an assert on an ancestor of X). The triggers therefore run as deferred
-- constraint triggers (`deferrable initially deferred`) and take one transaction-scoped advisory
-- lock (`pg_advisory_xact_lock(hashtext('dispatch-priority-members'), 0)`) before any read.
-- Deferred, they run at commit after the writer's statements and hold no lock that a waiting
-- writer waits on, so they add no deadlock; under the advisory lock each recompute sees every
-- transaction committed before it. `priority_members_recompute` refuses to run outside READ
-- COMMITTED because under REPEATABLE READ or SERIALIZABLE its reads would not see a commit made
-- while it waited for the advisory lock.
--
-- The depth bound is 32 (`refs.IssueDepthCap` / `parentDepthCapSQL`), matching every recursive
-- issue walk in the server, so a cycle committed by a raced reparent still terminates with the
-- exact same membership as the walk.
--
-- Lock order and pre-deploy census: every statement here is a `set`, `create table`, `create
-- index`, `create function` or `create trigger`, so the pre-deploy census exempts this migration
-- from `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or
-- rewritten). The triggers are created in `issues` then `priority_tuples` order, matching the
-- order writers lock those two tables (`issue_patch.go` updates `issues` before appending
-- `priority_tuples`), with a 500ms `lock_timeout` shorter than `deadlock_timeout`. `create
-- constraint trigger` takes SHARE ROW EXCLUSIVE on `issues` and `priority_tuples` (waits for
-- writers only, never for readers); no statement takes ACCESS EXCLUSIVE on `issues`, `asks`,
-- `graph_nodes`, `graph_tuples` or `artifacts`.
--
-- The fill's progress table and row live in the following migration
-- (`20261203101733_priority_members_fill.up.sql`) both so this migration stays catalog-only and so
-- the progress row's `pg_current_xact_id()` is strictly after the transaction that committed these
-- triggers.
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
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);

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

create or replace function priority_tuples_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.from_id], new.to_id, true);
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

create constraint trigger priority_tuples_priority_members
  after insert on priority_tuples
  deferrable initially deferred
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_tuples_priority_members_recompute();
