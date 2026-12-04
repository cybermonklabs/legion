-- 20261204112800_priority_members_recompute_ancestors.up.sql — priority_members_recompute reads
-- the `advances` facts of the issues its climb reaches, and no other, through
-- `priority_tuples_current`.
--
-- 20261203101732's recompute climbs at most 32 links along `issues.parent_key` from each target
-- issue (`above`), keeps the issues the climb reaches (`ancestors`), and reads the newest
-- `advances` fact of each (issue, priority) pair those issues state (`seeds`). Its `seeds` named
-- the issues as `t.from_id in (select ancestor_key from ancestors)`, and the planner, which
-- estimates the materialized `ancestors` at 200 rows, answered it on a database without
-- statistics with a hash semi-join over every `advances` fact of the database, read through
-- `priority_tuples_inbound` or through `priority_tuples_current` without `from_id` in its index
-- condition. So each call cost in proportion to the facts of the whole deployment, and every
-- write whose trigger calls it paid that at its commit: an issue inserted with a parent, a
-- reparent, an `advances` fact.
--
-- Here `seeds` reads the facts of each ancestor in a lateral subquery bound to it
-- (`t.from_id = anc.ancestor_key`): a nested loop over `ancestors` whose inner side is an index
-- scan of `priority_tuples_current` (`from_kind, from_id, kind, to_kind, to_id, seq desc`) with
-- `from_kind`, `from_id`, `kind` and `to_kind` in its index condition, which returns an
-- ancestor's facts in `to_id, seq desc` order, so the `distinct on` sorts nothing. The index's
-- predicate, `to_kind <> 'value'`, is implied by `t.to_kind = 'priority'`, so the planner may use
-- it. The subquery keeps 20261203101732's `distinct on (t.from_id, t.to_id) ... order by
-- t.from_id, t.to_id, t.seq desc` and `where newest.asserted`: `ancestors` holds each issue once,
-- so the newest fact of each (issue, priority) pair decides, as before. The rest of the body is
-- 20261203101732's, byte for byte: the READ COMMITTED refusal, the call of
-- `public.priority_members_lock()` before any read, the targets, the delete and the insert.
--
-- Measured on PostgreSQL 18 over issuelistseed's Scale(35,004) and Scale(70,008), each written in
-- one transaction with autovacuum off, so its commit runs the deferred triggers, which call the
-- function 31,571 and 63,117 times, on tables without statistics (self_time over calls in
-- pg_stat_user_functions, under `track_functions = 'all'`; plans from auto_explain):
--
--   - at that commit, 20261203101732's body cost 2.83 ms a call at 35,004 issues, and this body
--     0.41 ms at 35,004 and 0.38 ms at 70,008, in commits of 99.6 s, 22.3 s and 59.3 s; every
--     sampled plan of this body's statement (55 and 140) reads `priority_tuples_current` with
--     `from_id` in its index condition, and every one of the old body's (62) reads all the facts
--     through `priority_tuples_inbound`;
--   - over the same 2,000 calls for issues with a parent on each database, 20261203101732's body
--     cost 3.12 and 8.18 ms a call at 35,004 and 70,008 issues without statistics, and 0.95 and
--     0.83 ms after `vacuum (analyze)`; this body 0.67 and 0.69 ms, and 0.87 and 0.69 ms, its
--     plan the same index scan in all four;
--   - the membership is the same: the seeds of 35,004 issues under each body wrote the same
--     22,212 rows (count and md5 of `priority_members` in key order), and on the seed of 70,008
--     a recompute of every issue by either body wrote back the 44,424 rows its commit had written.
--
-- Locks and pre-deploy census: a `set` and one `create or replace function` of the same
-- signature, so the census exempts the migration as catalog-only; it reads, rewrites and refuses
-- no row and locks no existing table. The triggers of 20261203101732 and 20261203101733 call the
-- function by name, so every recompute that starts after this migration commits runs this body,
-- and the boot fill (store.FillPriorityMembers) calls it as before. A rollback to the release
-- before leaves this body in place, which writes the rows that release's body would.
set local lock_timeout = '500ms';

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
  insert into public.priority_members (priority_id, issue_key, own, inherited)
  select s.priority_id,
         a.issue_key,
         bool_or(a.depth = 0) as own,
         bool_or(a.depth > 0) as inherited
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  group by s.priority_id, a.issue_key;
end $$;
