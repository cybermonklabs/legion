-- 20261202012639_priority_members.up.sql
--
-- Why it exists. The priorities read walked the parent links on every request to find the
-- issues that advance each live priority. In the 24-hour baseline from 2026-11-30T04:00Z,
-- GET /api/v1/priorities served 56,729 requests at p50 335 ms, p95 687 ms and p99 1,295 ms.
-- Its `with recursive members_seed` statement ran 22,203 times at 479 ms per call and took
-- 1.4% of database statement time. The read finds membership in priority_members instead.
-- A separate migration builds issues_open_in_flight concurrently for the first fault.
--
-- The table holds one row per (issue, priority), including gone priorities so a priority
-- made live again needs no refresh. The newest advances tuple of the pair supplies own
-- membership only if it asserts the relation. An ancestor within 32 links that states the
-- same priority supplies carried membership.
-- Both flags can be true. The base tables still own every fact. Each row copies its issue's
-- project, status, close time, claim presence and newest event time. The four indexes serve
-- open work, recent closes, newest events by project, and parked work that originates a priority.
-- A parent link can cross projects. chain_projects holds the distinct projects from the
-- nearest issue that states the priority through the member issue, inclusive, in byte order.
-- Without that chain, a hidden project's stating issue could add visible descendants to a
-- reader's counts. The row policy that dispatch://INFRA-6168 gives this table is to check
-- every project in it; this migration adds no policy.
--
-- priority_members_event_at takes the time of last_seq, from the cached pair when it matches
-- or from events otherwise. priority_members_expected computes the rows from the base tables
-- alone for the migration's backfill and for priority_members_rebuild. The rebuild replaces
-- all rows after a restore or copy that bypasses the triggers. Run it with no writers active.
-- priority_members_refresh recomputes one subtree from its root's parent and its own tuples.
-- It deletes pairs that no longer hold, adds missing pairs and updates only changed rows.
--
-- The AFTER ROW triggers keep the projection in the same transaction as each input write.
-- They cover the preceding release and ordinary SQL and COPY, not just this server's routes:
--
--   - priority_members_issue_insert (priority_members_on_issue_insert) refreshes on insert
--     if the issue has a parent, children or advances tuples. This also covers copies that
--     load children or tuples before the issue.
--   - priority_members_issue_parent (priority_members_on_issue_parent) refreshes the subtree
--     when parent_key changes.
--   - priority_members_tuple (priority_members_on_tuple) refreshes the affected subtree on
--     insertion of an issue's advances assertion or retraction, if the issue exists.
--   - priority_members_issue_facts (priority_members_on_issue_facts) updates copied facts
--     when the issue writes their source columns. An append's AFTER trigger can see the event
--     inserted by the same statement, even when the appending build leaves the pair stale.
--     A project move refreshes the subtree because its rows can carry the changed project.
--   - priority_members_issue_delete (priority_members_on_issue_delete) removes the deleted
--     issue's rows. The projection needs no foreign key to issues.
--
-- Each function runs as its owner (security definer), pins search_path to pg_catalog, public
-- and names its tables by schema. A request writes as dispatch_app under the caller's viewer
-- with row security, but the projection must include every issue in the subtree, including
-- issues the writer cannot read. The priorities read calls none of these functions.
--
-- Lock order. The deployment dependency lock serializes closure changes. The refresh reads
-- the subtree after taking that lock, and takes issue row locks before touching projection
-- rows. It reads facts in a later statement, which sees writes that committed during the
-- row-lock wait. A fact writer arriving later waits for the refresh, then updates the rows it
-- left. Ordinary fact writes take no dependency lock; a project move is SQL-only, so its
-- refresh takes the deployment dependency lock itself. A status write updates its child row
-- before appending child.status on the parent. Refresh takes its issue row locks deepest first
-- to match that order. This build's reparent, create under a parent and advances writes take
-- the deployment dependency lock before any owner lock, so they hold it when the trigger runs.
--
-- Remaining deadlock risk. An advances write on the preceding build takes its owner lock
-- before the tuple trigger takes the deployment dependency lock. A reparent takes the
-- dependency lock first. When it waits for that owner, the two writes can deadlock. During a
-- rollout with overlapping builds the reparent can come from either build. A one-replica
-- Recreate rollout avoids overlap, but rolling back to the preceding build leaves this
-- expand-only migration and its triggers installed. Two writes from that build alone, an
-- advances write and a reparent, can therefore deadlock. Postgres aborts one with 40P01
-- (HTTP 500 for that request). The projection remains exact because the transaction rolls back.
--
-- Installing the triggers blocks writes to issues and priority_tuples until the backfill
-- commits. The short lock timeout lets the runner retry a table-lock wait. The pre-deploy
-- census holds both tables to its size limit because the migration also fills the projection.
-- Its own census counts issues with a parent chain beyond the 32-link cap, including cycles.
set local lock_timeout = '500ms';

create table public.priority_members (
  issue_key text not null,
  priority_id text not null,
  own boolean not null,
  carried boolean not null,
  project_key text not null,
  chain_projects text[] not null,
  status text not null,
  closed_at timestamptz,
  claimed boolean not null,
  newest_event_at timestamptz,
  primary key (issue_key, priority_id),
  check (own or carried)
);

-- The event of last_seq is the newest by sequence, not by timestamp. A legacy append may leave
-- the cached pair stale. No event exists when last_seq is zero.
-- The owner can read that event even when the writer cannot read its issue.
create function public.priority_members_event_at(p_key text, p_seq bigint, p_at timestamptz, p_at_seq bigint)
returns timestamptz
language sql stable security definer set search_path = pg_catalog, public
as $$
  select case when p_seq = 0 then null
              when p_at_seq = p_seq then p_at
              else (select e.created_at from public.events e where e.issue_key = p_key and e.seq = p_seq)
         end;
$$;

-- The backfill and rebuild read only base tables. Each current assertion reaches its issue
-- and descendants at most refs.IssueDepthCap links away. A walk stops at a descendant that
-- restates the priority: it still supplies carried there, but that issue's own walk supplies
-- the projects of the shorter chain for its descendants. The nearest assertion gives each
-- row its chain_projects for the reader policy in dispatch://INFRA-6168.
-- The owner reads every issue and tuple so neither operation omits rows hidden from the caller.
create function public.priority_members_expected() returns setof public.priority_members
language sql stable security definer set search_path = pg_catalog, public
as $$
  with recursive newest as (
    select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
    from public.priority_tuples t
    where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
    order by t.from_id, t.to_id, t.seq desc
  ), stated as materialized (
    select from_id as issue_key, to_id as priority_id from newest where asserted
  ), spread(issue_key, priority_id, depth, chain_projects) as (
    select i.key, o.priority_id, 0, array[i.project_key]
    from stated o join public.issues i on i.key = o.issue_key
    union all
    select child.key, s.priority_id, s.depth + 1,
           case when child.project_key = any(s.chain_projects) then s.chain_projects
                else pg_catalog.array_append(s.chain_projects, child.project_key) end
    from spread s join public.issues child on child.parent_key = s.issue_key
    left join stated o on s.depth > 0 and (o.issue_key, o.priority_id) = (s.issue_key, s.priority_id)
    where s.depth < 32 and o.issue_key is null
  ), members as materialized (
    select distinct on (s.issue_key, s.priority_id)
           s.issue_key, s.priority_id, s.depth = 0 as own,
           pg_catalog.bool_or(s.depth > 0) over (partition by s.issue_key, s.priority_id) as carried,
           s.chain_projects
    from spread s
    order by s.issue_key, s.priority_id, s.depth
  ), facts as materialized (
    select i.key, i.project_key, i.status, i.closed_at, i.claimed_by is not null as claimed,
           public.priority_members_event_at(i.key, i.last_seq, i.last_event_at, i.last_event_at_seq) as newest_event_at
    from public.issues i join (select distinct issue_key from members) m on m.issue_key = i.key
  )
  select m.issue_key, m.priority_id, m.own, m.carried, f.project_key,
         case when pg_catalog.cardinality(m.chain_projects) = 1 then m.chain_projects
              else array(select project
                         from pg_catalog.unnest(m.chain_projects) as project order by project collate "C") end,
         f.status, f.closed_at, f.claimed, f.newest_event_at
  from members m join facts f on f.key = m.issue_key;
$$;

-- A restore or copy that bypassed triggers calls this with no writers running.
-- It replaces membership for every project as the owner.
create function public.priority_members_rebuild() returns void
language sql security definer set search_path = pg_catalog, public
as $$
  delete from public.priority_members;
  insert into public.priority_members select * from public.priority_members_expected();
$$;

-- The deployment dependency lock serializes closure changes. Lock the whole subtree before
-- reading facts or changing projection rows. A status write appends to the child then the
-- parent, so acquire issue row locks deepest first to match that order.
-- The owner reads the parent and the whole subtree regardless of what the writer can read.
--
-- Every create under a parent, reparent and advances write runs this function, so each of its
-- statements reads issues, priority_members and priority_tuples by key, under the generic plan
-- a trigger's statements settle on as under any other. The walk steps through
-- issues_parent_key. The lock is a statement of its own: it reads the walk's keys, deepest
-- first, from unnest with ordinality, whose rows come out in that order, so the join probes
-- issues_pkey once for each key and locks the rows as they come, with no sort. The deployment
-- dependency lock held above keeps the parent links still between the two statements. Written
-- with the walk joined to issues to lock its rows, and with plain joins below, the generic plan
-- hashed the whole of issues and of priority_members for each call: writing the corpus of the
-- priorities read at ten times its issues ran this function 34,094 times at 28.3 ms each, and a
-- refresh of one leaf read 1,128 heap pages of issues and 1,211 of priority_members on a
-- database of 28,049 issues, against 5 and 8 as written here
-- (TestAPriorityMembersRefreshReadsItsSubtreeAndNotTheTables).
create function public.priority_members_refresh(root text) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  subtree_keys text[];
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);

  select pg_catalog.array_agg(walked.key order by walked.depth desc, walked.key) into subtree_keys
  from (
    with recursive subtree(key, depth) as (
      select i.key, 0 from public.issues i where i.key = root
      union all
      select child.key, s.depth + 1
      from subtree s join public.issues child on child.parent_key = s.key
      where s.depth < 32
    )
    select subtree.key, subtree.depth from subtree
  ) walked;
  if subtree_keys is null then
    return;
  end if;
  perform 1
  from pg_catalog.unnest(subtree_keys) with ordinality ordered(key, place)
  join public.issues i on i.key = ordered.key
  order by ordered.place
  for no key update of i;

  -- This statement's snapshot sees facts committed by writers that the row locks waited for.
  -- Seed carried membership with the root's parent's stored chains and with each issue's
  -- own relations. Each step adds the child's project if absent. A descendant that states
  -- the priority keeps its carried flag, but only its own chain continues below it. The
  -- server limits the entire parent chain to 32 links, so the parent's stored set needs no cut.
  --
  -- Each join to issues, priority_members or priority_tuples is a lateral that the planner
  -- cannot flatten (`offset 0`, `distinct on`), so it probes that table's key once for each row
  -- of the subtree rather than hashing the table.
  with recursive subtree as materialized (
    select i.key, i.parent_key, i.project_key from public.issues i where i.key = any(subtree_keys)
  ), own as materialized (
    select s.key as issue_key, n.to_id as priority_id, s.project_key
    from subtree s cross join lateral (
      select distinct on (t.to_id) t.to_id, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue' and t.from_id = s.key and t.kind = 'advances' and t.to_kind = 'priority'
      order by t.to_id, t.seq desc
    ) n
    where n.asserted
  ), carried(issue_key, priority_id, chain_projects, steps) as (
    -- steps bounds the descent at the cap, as every walk of the chain is bounded, so a cycle a
    -- writer outside the routes committed ends the descent rather than the transaction.
    (
      select s.key, p.priority_id,
             case when s.project_key = any(p.chain_projects) then p.chain_projects
                  else pg_catalog.array_append(p.chain_projects, s.project_key) end,
             1
      from subtree s cross join lateral (
        select p.priority_id, p.chain_projects from public.priority_members p
        where p.issue_key = s.parent_key offset 0
      ) p
      where s.key = root
      union all
      select s.key, o.priority_id,
             case when s.project_key = o.project_key then array[s.project_key]
                  else array[o.project_key, s.project_key] end,
             1
      from subtree s join own o on o.issue_key = s.parent_key
    )
    union all
    select s.key, c.priority_id,
           case when s.project_key = any(c.chain_projects) then c.chain_projects
                else pg_catalog.array_append(c.chain_projects, s.project_key) end,
           c.steps + 1
    from subtree s join carried c on c.issue_key = s.parent_key
    where c.steps < 32 and not exists (
      select 1 from own o where (o.issue_key, o.priority_id) = (c.issue_key, c.priority_id)
    )
  ), members as materialized (
    select issue_key, priority_id, o.issue_key is not null as own, c.issue_key is not null as carried,
           case when o.issue_key is not null then array[o.project_key]
                when pg_catalog.cardinality(c.chain_projects) = 1 then c.chain_projects
                else array(select project
                           from pg_catalog.unnest(c.chain_projects) as project order by project collate "C") end as chain_projects
    from own o full join carried c using (issue_key, priority_id)
  ), facts as materialized (
    select i.key, i.project_key, i.status, i.closed_at, i.claimed_by is not null as claimed,
           public.priority_members_event_at(i.key, i.last_seq, i.last_event_at, i.last_event_at_seq) as newest_event_at
    from (select distinct issue_key from members) m
    cross join lateral (
      select i.key, i.project_key, i.status, i.closed_at, i.claimed_by, i.last_seq, i.last_event_at, i.last_event_at_seq
      from public.issues i
      where i.key = m.issue_key
      offset 0
    ) i
  ), expected as materialized (
    select m.issue_key, m.priority_id, m.own, m.carried, f.project_key, m.chain_projects, f.status,
           f.closed_at, f.claimed, f.newest_event_at
    from members m join facts f on f.key = m.issue_key
  ), removed as (
    delete from public.priority_members p
    where p.issue_key = any(subtree_keys)
      and not exists (select 1 from expected e where (e.issue_key, e.priority_id) = (p.issue_key, p.priority_id))
  )
  insert into public.priority_members
  select e.* from expected e
  left join lateral (
    select p.own, p.carried, p.project_key, p.chain_projects, p.status, p.closed_at, p.claimed, p.newest_event_at
    from public.priority_members p
    where p.issue_key = e.issue_key and p.priority_id = e.priority_id
    offset 0
  ) p on true
  where (p.own, p.carried, p.project_key, p.chain_projects, p.status, p.closed_at, p.claimed, p.newest_event_at)
        is distinct from (e.own, e.carried, e.project_key, e.chain_projects, e.status, e.closed_at, e.claimed, e.newest_event_at)
  on conflict (issue_key, priority_id) do update
  set own = excluded.own, carried = excluded.carried, project_key = excluded.project_key,
      chain_projects = excluded.chain_projects, status = excluded.status,
      closed_at = excluded.closed_at, claimed = excluded.claimed,
      newest_event_at = excluded.newest_event_at;
end;
$$;

-- A standalone insert without membership inputs needs no dependency lock. A copy can insert
-- tuples or children before the issue, so both orders can start the refresh.
-- The owner checks for children and tuples without filtering them by the writer's viewer.
create function public.priority_members_on_issue_insert() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  if new.parent_key is not null
     or exists (select 1 from public.issues i where i.parent_key = new.key)
     or exists (select 1 from public.priority_tuples t
                where t.from_kind = 'issue' and t.from_id = new.key and t.kind = 'advances' and t.to_kind = 'priority') then
    perform public.priority_members_refresh(new.key);
  end if;
  return null;
end;
$$;

-- A reparent replaces the membership inherited by the issue and its descendants.
-- The owner refreshes descendants even where the writer cannot read them.
create function public.priority_members_on_issue_parent() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  perform public.priority_members_refresh(new.key);
  return null;
end;
$$;

-- An assertion or retraction can change the issue's own relation and its descendants' carried set.
-- The owner can find the issue and refresh the subtree even where the writer cannot read it.
create function public.priority_members_on_tuple() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  if exists (select 1 from public.issues i where i.key = new.from_id) then
    perform public.priority_members_refresh(new.from_id);
  end if;
  return null;
end;
$$;

-- A fact write already holds the issue's row lock. The AFTER trigger sees the event appended by
-- the same statement, including when an older build leaves the cached pair stale.
-- The owner updates every projection row of the issue, including rows the writer cannot read.
-- A project move changes the chains below the issue as well as its own facts. No API route
-- moves an issue between projects (api/project_scope.go); the SQL write takes the deployment
-- dependency lock through the refresh.
create function public.priority_members_on_issue_facts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  event_at timestamptz;
begin
  if old.project_key is distinct from new.project_key then
    perform public.priority_members_refresh(new.key);
    return null;
  end if;
  if not exists (select 1 from public.priority_members p where p.issue_key = new.key) then
    return null;
  end if;
  event_at := public.priority_members_event_at(new.key, new.last_seq, new.last_event_at, new.last_event_at_seq);
  update public.priority_members p
  set status = new.status, closed_at = new.closed_at,
      claimed = new.claimed_by is not null, newest_event_at = event_at
  where p.issue_key = new.key
    and (p.status, p.closed_at, p.claimed, p.newest_event_at)
        is distinct from (new.status, new.closed_at, new.claimed_by is not null, event_at);
  return null;
end;
$$;

-- The projection has no foreign key to issues; deleting an issue removes its own rows.
-- The owner removes all those rows, including any hidden from the writer.
create function public.priority_members_on_issue_delete() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  delete from public.priority_members where issue_key = old.key;
  return null;
end;
$$;

create trigger priority_members_issue_insert after insert on public.issues
  for each row execute function public.priority_members_on_issue_insert();
create trigger priority_members_issue_parent after update of parent_key on public.issues
  for each row when (old.parent_key is distinct from new.parent_key)
  execute function public.priority_members_on_issue_parent();
create trigger priority_members_issue_facts
  after update of status, closed_at, claimed_by, project_key, last_seq, last_event_at, last_event_at_seq on public.issues
  for each row execute function public.priority_members_on_issue_facts();
create trigger priority_members_issue_delete after delete on public.issues
  for each row execute function public.priority_members_on_issue_delete();
create trigger priority_members_tuple after insert on public.priority_tuples
  for each row when (new.from_kind = 'issue' and new.kind = 'advances')
  execute function public.priority_members_on_tuple();

-- Keep the backfill as a migration statement so the census sees that it writes rows.
insert into public.priority_members select * from public.priority_members_expected();

-- The indexes are built from the filled table, once each, rather than kept row by row as the
-- backfill inserts while the triggers above hold writes to issues and priority_tuples.
--
-- Open counts by status, the open work in flight under each priority that the first fault
-- reads, recent closes by priority, and each project's newest event. The open index leads with
-- status after the priority, so the first fault's `status in` (model.IssueStatusesInFlight) is
-- a range of it, and the counts filter the project, which the read can name or not, as they go.
-- With project_key second, the first fault read the priority's open rows of every status, and
-- under a visibility map that no vacuum had set yet the planner read them from
-- priority_members_newest instead: every row of the priority, closed ones included, from the
-- heap. On the seeded corpus of TestPrioritiesReadKeepsItsPlans the summary read 411 shared
-- buffers that way and reads 78 through this index.
create index priority_members_open on public.priority_members (priority_id, status, project_key)
  include (claimed, issue_key) where closed_at is null;
create index priority_members_closed on public.priority_members (priority_id, closed_at)
  where closed_at is not null;
create index priority_members_newest on public.priority_members
  (priority_id, project_key, newest_event_at desc nulls last);

-- Only an issue that states a priority and does not inherit it is a parked origin.
create index priority_members_origins on public.priority_members (priority_id, project_key)
  include (issue_key) where own and not carried and closed_at is null and status in ('backlog', 'icebox');

