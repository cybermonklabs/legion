-- replaces: 20261206095642_priority_members_order.up.sql sha256:bca043814f79f85f13e2735728f7397fde5fc74ce5d7a4c88762247334590f33
-- replaces: 20261206095642_priority_members_order.up.sql sha256:f838e92919710b84010b24fa7c73f0eeb5fc1490f2fe294a8c51dca66dfc0b9d
-- 20261206095642_priority_members_order.up.sql — the two issue fields a priority's issue list is
-- ordered by beyond the status 20261206010100 stores, stored on each row of `priority_members`
-- (20261203101732), the recompute that writes them with the row, and the function of the trigger
-- 20261206095643 creates to keep the rank.
--
-- GET /api/v1/issues orders its rows by the lifecycle status, the rank, the creation time and the
-- key (api/issue_queries.go, issueListOrder), and a priority's page of its issues read every member
-- issue's `issues` row to sort them all before it cut the page. 20261206010100 stores the status
-- and the close of each member issue; this migration stores `rank`, in the byte order `issues.rank`
-- compares in (`collate "C"`, 0049), and `created_at`. With the key, which the row has, the four
-- are the listing's order, and 20261206095645's index on them serves a page of one priority in that
-- order with no sort (api/priority_page.go, priorityPageQuery). A row holds its issue's two values,
-- the same on every row of the issue.
--
-- `priority_members_recompute`, the table's one inserter of rows, writes the two with each row it
-- inserts, from the issue as it reads it under the table's advisory lock, so every row it inserts
-- from now on, whether a trigger or a fill calls it, carries them. `created_at` is written when an
-- issue is made and never again, so the recompute and the fill write it and no trigger keeps it.
-- `rank` moves with a write of the board's order, which `issues_priority_members_rank`
-- (20261206095643) writes onto the issue's rows in place. A row written before this migration
-- holds both null until the fill whose progress row 20261206095644 creates writes them, and the
-- listing reads them only once that fill has recorded itself done (api/priority_queries.go,
-- priorityMembersOrderFilled).
--
-- `issues_priority_members_rank`, the function of 20261206095643's trigger, takes the table's lock
-- shared, as the triggers of 20261206010101 take it, through `priority_members_trigger_lock`: it
-- writes only the rows of the one issue whose `issues` row the write that fired it holds, so it
-- needs no immediate twin (20261206010101_priority_members_fields_trigger.up.sql, the common
-- priority_members lock commentary).
--
-- The release before names its own columns of `priority_members` in every statement it sends,
-- and inserts no row of it: its fields fill updates only the seven values 20261206010100 stores,
-- in place, and deletes the rows of issues that are gone. So it serves beside these columns. A
-- rollback to it leaves them, and its writes still fire the triggers, which keep them.
--
-- Locks: the `alter table` adds nullable columns with no default, which writes the catalog alone
-- and reads and rewrites no row; the rest are a `set` and `create or replace function`. It takes
-- `priority_members` ACCESS EXCLUSIVE under this migration's `lock_timeout`, shorter than
-- `deadlock_timeout`, holds it until the migration's transaction commits with its version record,
-- and locks no other existing table, for the reason 20261206010100 gives: the trigger is therefore
-- 20261206095643's, a migration of its own.
set local lock_timeout = '500ms';

alter table priority_members
  add column rank text collate "C",
  add column created_at timestamptz;

-- priority_members_recompute is 20261206010100's, with the insert taking the rank and the creation
-- time of each row's issue beside its seven values: the membership it computes is the same, read
-- the same way under the same lock, which it takes exclusive.
create or replace function priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql as $$
declare
  v_targets text[];
begin
  -- Serialize all writers of priority_members (triggers and fill batches) before any read so each
  -- recompute reads a state strictly after every writer that held this lock before it.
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

-- issues_priority_members_rank writes the issue's rank, as the update that fired it left it, onto
-- its rows, under the table's lock in shared mode, as issues_priority_members_fields writes the
-- four fields.
create or replace function issues_priority_members_rank() returns trigger language plpgsql as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_rank', false);
  update public.priority_members
  set rank = new.rank
  where issue_key = new.key
    and rank is distinct from new.rank;
  return null;
end $$;
