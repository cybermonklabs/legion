-- The priorities read counts one row per (issue, priority), including gone priorities so a
-- priority made live again needs no refresh. The base tables still own every fact.
--
-- The triggers keep both builds' writes current during a roll. A legacy advances writer takes
-- the dependency lock inside the trigger, after its owner lock; it can deadlock with a writer
-- holding the dependency lock while waiting for that owner. This build takes the dependency
-- lock first, and a single-replica Recreate rollout does not run the two builds together.
--
-- Installing the triggers fences issue and tuple writes until the backfill commits. The shorter
-- lock wait allows the runner to retry instead of deadlocking with a writer whose table lock
-- order differs. The census holds both tables to the size limit because the backfill reads rows.
set local lock_timeout = '500ms';

create table public.priority_members (
  issue_key text not null,
  priority_id text not null,
  own boolean not null,
  carried boolean not null,
  project_key text not null,
  status text not null,
  closed_at timestamptz,
  claimed boolean not null,
  newest_event_at timestamptz,
  primary key (issue_key, priority_id),
  check (own or carried)
);

-- Open counts by project and status, recent closes by priority, and each project's newest event.
create index priority_members_open on public.priority_members (priority_id, project_key, status)
  include (claimed, issue_key) where closed_at is null;
create index priority_members_closed on public.priority_members (priority_id, closed_at)
  where closed_at is not null;
create index priority_members_newest on public.priority_members
  (priority_id, project_key, newest_event_at desc nulls last);

-- Only an issue that states a priority and does not inherit it is a parked origin.
create index priority_members_origins on public.priority_members (priority_id, project_key)
  include (issue_key) where own and not carried and closed_at is null and status in ('backlog', 'icebox');

-- The event of last_seq is the newest by sequence, not by timestamp. A legacy append may leave
-- the cached pair stale. No event exists when last_seq is zero.
create function public.priority_members_event_at(p_key text, p_seq bigint, p_at timestamptz, p_at_seq bigint)
returns timestamptz language sql stable as $$
  select case when p_seq = 0 then null
              when p_at_seq = p_seq then p_at
              else (select e.created_at from public.events e where e.issue_key = p_key and e.seq = p_seq)
         end;
$$;

-- The backfill and rebuild read only base tables. Each asserted current tuple reaches its issue
-- and descendants at most refs.IssueDepthCap links away. Grouping gives a pair both flags when
-- an issue states the same priority it inherits.
create function public.priority_members_expected() returns setof public.priority_members
language sql stable as $$
  with recursive newest as (
    select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
    from public.priority_tuples t
    where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
    order by t.from_id, t.to_id, t.seq desc
  ), spread(issue_key, priority_id, depth) as (
    select i.key, n.to_id, 0
    from newest n join public.issues i on i.key = n.from_id
    where n.asserted
    union all
    select child.key, s.priority_id, s.depth + 1
    from spread s join public.issues child on child.parent_key = s.issue_key
    where s.depth < 32
  ), members as materialized (
    select s.issue_key, s.priority_id, pg_catalog.bool_or(s.depth = 0) as own,
           pg_catalog.bool_or(s.depth > 0) as carried
    from spread s
    group by s.issue_key, s.priority_id
  ), facts as materialized (
    select i.key, i.project_key, i.status, i.closed_at, i.claimed_by is not null as claimed,
           public.priority_members_event_at(i.key, i.last_seq, i.last_event_at, i.last_event_at_seq) as newest_event_at
    from public.issues i join (select distinct issue_key from members) m on m.issue_key = i.key
  )
  select m.issue_key, m.priority_id, m.own, m.carried, f.project_key, f.status,
         f.closed_at, f.claimed, f.newest_event_at
  from members m join facts f on f.key = m.issue_key;
$$;

-- A restore or copy that bypassed triggers calls this with no writers running.
create function public.priority_members_rebuild() returns void
language sql as $$
  delete from public.priority_members;
  insert into public.priority_members select * from public.priority_members_expected();
$$;

-- The deployment dependency lock serializes closure changes. Lock the whole subtree before
-- reading facts or changing projection rows. A status write appends to the child then the
-- parent, so acquire issue row locks deepest first to match that order.
create function public.priority_members_refresh(root text) returns void
language plpgsql as $$
declare
  subtree_keys text[];
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-issue-dependencies-deployment'), 0);

  select pg_catalog.array_agg(locked.key) into subtree_keys
  from (
    with recursive subtree(key, depth) as (
      select i.key, 0 from public.issues i where i.key = root
      union all
      select child.key, s.depth + 1
      from subtree s join public.issues child on child.parent_key = s.key
      where s.depth < 32
    )
    select i.key
    from subtree s join public.issues i on i.key = s.key
    order by s.depth desc, i.key
    for no key update of i
  ) locked;
  if subtree_keys is null then
    return;
  end if;

  -- This statement's snapshot sees facts committed by writers that the row locks waited for.
  -- Seed carried membership from the root's parent and each issue's own relations. Then pass
  -- carried membership down; UNION coalesces two ancestors stating the same priority. The
  -- server limits the entire parent chain to 32 links, so the parent's stored set needs no cut.
  with recursive subtree as materialized (
    select i.key, i.parent_key from public.issues i where i.key = any(subtree_keys)
  ), own as materialized (
    select s.key as issue_key, n.to_id as priority_id
    from subtree s cross join lateral (
      select distinct on (t.to_id) t.to_id, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue' and t.from_id = s.key and t.kind = 'advances' and t.to_kind = 'priority'
      order by t.to_id, t.seq desc
    ) n
    where n.asserted
  ), carried(issue_key, priority_id) as (
    (
      select s.key, p.priority_id
      from subtree s join public.priority_members p on p.issue_key = s.parent_key
      where s.key = root
      union
      select s.key, o.priority_id from subtree s join own o on o.issue_key = s.parent_key
    )
    union
    select s.key, c.priority_id from subtree s join carried c on c.issue_key = s.parent_key
  ), members as materialized (
    select issue_key, priority_id, o.issue_key is not null as own, c.issue_key is not null as carried
    from own o full join carried c using (issue_key, priority_id)
  ), facts as materialized (
    select i.key, i.project_key, i.status, i.closed_at, i.claimed_by is not null as claimed,
           public.priority_members_event_at(i.key, i.last_seq, i.last_event_at, i.last_event_at_seq) as newest_event_at
    from (select distinct issue_key from members) m join public.issues i on i.key = m.issue_key
  ), expected as materialized (
    select m.issue_key, m.priority_id, m.own, m.carried, f.project_key, f.status,
           f.closed_at, f.claimed, f.newest_event_at
    from members m join facts f on f.key = m.issue_key
  ), removed as (
    delete from public.priority_members p
    where p.issue_key = any(subtree_keys)
      and not exists (select 1 from expected e where (e.issue_key, e.priority_id) = (p.issue_key, p.priority_id))
  )
  insert into public.priority_members
  select e.* from expected e
  left join public.priority_members p using (issue_key, priority_id)
  where (p.own, p.carried, p.project_key, p.status, p.closed_at, p.claimed, p.newest_event_at)
        is distinct from (e.own, e.carried, e.project_key, e.status, e.closed_at, e.claimed, e.newest_event_at)
  on conflict (issue_key, priority_id) do update
  set own = excluded.own, carried = excluded.carried, project_key = excluded.project_key,
      status = excluded.status, closed_at = excluded.closed_at, claimed = excluded.claimed,
      newest_event_at = excluded.newest_event_at;
end;
$$;

-- A standalone insert without membership inputs needs no dependency lock. A copy can insert
-- tuples or children before the issue, so both orders can start the refresh.
create function public.priority_members_on_issue_insert() returns trigger
language plpgsql as $$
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
create function public.priority_members_on_issue_parent() returns trigger
language plpgsql as $$
begin
  perform public.priority_members_refresh(new.key);
  return null;
end;
$$;

-- An assertion or retraction can change the issue's own relation and its descendants' carried set.
create function public.priority_members_on_tuple() returns trigger
language plpgsql as $$
begin
  if exists (select 1 from public.issues i where i.key = new.from_id) then
    perform public.priority_members_refresh(new.from_id);
  end if;
  return null;
end;
$$;

-- A fact write already holds the issue's row lock. The AFTER trigger sees the event appended by
-- the same statement, including when an older build leaves the cached pair stale.
create function public.priority_members_on_issue_facts() returns trigger
language plpgsql as $$
declare
  event_at timestamptz;
begin
  if not exists (select 1 from public.priority_members p where p.issue_key = new.key) then
    return null;
  end if;
  event_at := public.priority_members_event_at(new.key, new.last_seq, new.last_event_at, new.last_event_at_seq);
  update public.priority_members p
  set project_key = new.project_key, status = new.status, closed_at = new.closed_at,
      claimed = new.claimed_by is not null, newest_event_at = event_at
  where p.issue_key = new.key
    and (p.project_key, p.status, p.closed_at, p.claimed, p.newest_event_at)
        is distinct from (new.project_key, new.status, new.closed_at, new.claimed_by is not null, event_at);
  return null;
end;
$$;

-- The projection has no foreign key to issues; deleting an issue removes its own rows.
create function public.priority_members_on_issue_delete() returns trigger
language plpgsql as $$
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
