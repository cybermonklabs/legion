-- 20261216054449_priority_members_inherited_via.up.sql — the projects of the issues each row of
-- `priority_members` (20261203101732) inherits its priority through, stored on the row, and the
-- recompute that writes them with it.
--
-- A caller who does not see every project reads a priority's members held to the issues it sees:
-- an issue advances a priority for it when the issue states the priority itself, or when an issue
-- above it states it and the caller sees every issue on the stretch between them, the stating one
-- included (api/issue_queries.go: the descent of issueAdvancesFilterTermsJoining and the climb of
-- issueAdvancesWalkSeenBy). The held reads walked each member's chain on every request to answer
-- that. `inherited_via` answers it from the row: on a row that inherits (`inherited`), the projects
-- of the issues from the one above the row's issue up to the nearest issue above it that states the
-- priority, that one included, each once; null on a row that does not inherit. An issue has one
-- parent, so the issues above it are one chain, and the stretch up to a farther issue that states
-- the priority holds the stretch up to the nearest one: a caller reaches the priority through some
-- issue above exactly when it sees every project of the nearest one's stretch. So a held read tests
-- the row's projects against the projects the caller sees (access.ProjectsClause) and climbs
-- nothing (api/issue_queries.go, priorityMemberSeen).
--
-- `priority_members_recompute`, the table's one writer of rows, writes the column with each row it
-- inserts, from the climb it reads the membership from, under the table's advisory lock. A write
-- that changes which issue above a row states its priority already recomputes the row: a
-- relation's write (20261203101733) recomputes the stating issue's subtree, and a move of an issue
-- under another parent (20261203101732) the moved issue's. The projects on the stretch change also
-- with a move of one of its issues to another project, which no route writes (api/project_scope.go)
-- and a write of the database can: 20261216054450's trigger recomputes the moved issue's subtree
-- then. A row written before this migration holds the column null until the fill whose progress
-- row 20261216054451 creates recomputes its issue's rows, and no read takes the column until that
-- fill has recorded itself done (api/issue_queries.go, priorityMembersInheritedViaFilled).
--
-- The release before names its own columns of `priority_members` in every statement it sends, and
-- writes no row of it, so it serves beside this column. A rollback to it leaves the column, and its
-- writes still fire the triggers, which keep it.
--
-- Locks: the `alter table` adds a nullable column with no default, which writes the catalog alone
-- and reads and rewrites no row, and the rest is `create function`. It holds `priority_members`
-- ACCESS EXCLUSIVE for the catalog write alone, under a 500ms `lock_timeout` shorter than
-- `deadlock_timeout`, and locks no other existing table, for the reason 20261206010100 gives: the
-- trigger is therefore 20261216054450's, a migration of its own.
set local lock_timeout = '500ms';

alter table priority_members
  add column inherited_via text[];

-- priority_members_recompute is 20261206095642's, with each row taking the projects of the stretch
-- of its issue's climb from depth 1 to the least depth of an issue that states the row's priority
-- (`nearest`): the membership it computes is the same, read the same way under the same lock, which
-- it takes exclusive.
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
  ),
  members as materialized (
    select s.priority_id,
           a.issue_key,
           bool_or(a.depth = 0) as own,
           min(a.depth) filter (where a.depth > 0) as nearest
    from above a
    join seeds s on s.issue_key = a.ancestor_key
    group by s.priority_id, a.issue_key
  ),
  vias as (
    select m.priority_id, m.issue_key, array_agg(distinct p.project_key order by p.project_key) as via
    from members m
    join above b on b.issue_key = m.issue_key and b.depth between 1 and m.nearest
    join public.issues p on p.key = b.ancestor_key
    group by m.priority_id, m.issue_key
  )
  insert into public.priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
                                       last_seq, last_event_at, last_event_at_seq, rank, created_at, inherited_via)
  select m.priority_id,
         m.issue_key,
         m.own,
         m.nearest is not null as inherited,
         i.project_key,
         i.status,
         i.closed_at,
         i.claimed_by is not null as claimed,
         i.last_seq,
         i.last_event_at,
         i.last_event_at_seq,
         i.rank,
         i.created_at,
         v.via
  from members m
  join public.issues i on i.key = m.issue_key
  left join vias v on v.priority_id = m.priority_id and v.issue_key = m.issue_key;
end $$;
