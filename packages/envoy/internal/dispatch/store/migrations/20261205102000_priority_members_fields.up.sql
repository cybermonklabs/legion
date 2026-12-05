-- 20261205102000_priority_members_fields.up.sql — the issue fields that GET /api/v1/priorities
-- counts, narrows to a project and climbs from, and the newest-event pair it dates each priority
-- by, stored on each row of `priority_members` (20261203101732), and the recompute that writes
-- them with the row.
--
-- The full read counts each priority's work by status, open, claimed and closed recently, narrows
-- it to the projects a request names, and starts the second fault's climb from the open issues in
-- backlog or icebox that state a priority (api/priority_queries.go). Each of those reads four
-- fields of the member issue and nothing else of it: `project_key`, `status`, `closed_at`, and
-- whether `claimed_by` is null. Its newest event under each priority reads three more: the
-- issue's `last_seq` and its newest-event pair, `last_event_at` and `last_event_at_seq`
-- (20261125143901). Stored beside the membership, they let the read count, narrow and date from
-- `priority_members` alone, where it read every member issue's wide `issues` row. A row holds its
-- issue's seven values, the same on every row of the issue, and `claimed` is
-- `claimed_by is not null`, the one thing of the claim the counts read. The title, the assignee and
-- the claim's actor and time, which only a fault list's at most 50 rows show, stay in `issues`.
--
-- `priority_members_recompute`, the table's one writer of rows, writes the seven with each row it
-- inserts, from the issue as it reads it under the table's advisory lock, so every row a trigger or
-- a fill writes from now on carries them. A row written before this migration holds them null
-- until the fill whose progress row 20261205102002 creates writes them, and the read reads them
-- only once that fill has recorded itself done (api/priority_queries.go,
-- priorityMembersFieldsFilled). The three functions below are those of the triggers 20261205102001
-- puts on `issues`. The first two update the values of the issue's existing rows in place, and the
-- third deletes a deleted issue's rows; none inserts a row, which `priority_members_recompute`
-- alone does:
--   - `issues_priority_members_fields`, after an update that changes one of the four fields: it
--     writes the issue's four fields onto that issue's rows, so they take its new fields at the
--     commit of the write. A change of these fields moves no membership. Each update that changes
--     a field queues a firing of its own, which runs at the commit in the order of the updates, so
--     the last firing writes the values the transaction leaves; a recompute in the same commit
--     reads the issue as the commit leaves it, and one in another transaction has committed before
--     this function is granted the lock, so the update reads the rows it wrote.
--   - `issues_priority_members_pair`, after an update that changes `last_seq` or the pair, which
--     every event append makes (events/broker.go, QueueAppendWithLogins): it writes the issue's
--     `last_seq` and pair onto that issue's rows, which `priority_members_recompute` writes no other
--     way between two recomputes of the issue. It is a trigger in the database rather than a
--     statement of the append, so it runs whichever build appends: a process of the release before
--     appends during a roll and after a rollback, and the rows still follow its appends.
--   - `issues_priority_members_delete`, after a delete of an issue: it deletes that issue's rows.
--     20261203101732 declares no foreign key to `issues`, and one now would scan the filled table
--     to validate it. Without this, a deleted issue's rows would stay: the full read over the
--     stored fields (priorityStoredFieldTerms) reads `priority_members` with no join to `issues`,
--     so it would count them, and the census would count them as rows the walk lacks.
--
-- The pair's trigger and the lock: an append is the hottest write there is, so the function writes
-- only the rows of its one issue, and only where they hold another pair, and it runs deferred, at
-- the append's commit, as every writer of the table runs. It takes `priority_members_lock` first,
-- the lock every recompute and every fill batch holds before it reads an issue, and reads the
-- issue's rows after it: a recompute that read the issue before the append committed, and wrote
-- its rows with the pair before it, has committed by then, and the update writes the append's pair
-- over those rows; one that runs after the append committed reads the append's pair itself. Without
-- the lock, an update that began before such a recompute committed would find the rows the
-- recompute replaced gone and write none of the new ones, and the pair the recompute read would
-- stand. The lock is held from the trigger to the end of the append's commit, as every holder holds
-- it, so appends that commit at once take it one after another for that span; the append holds no
-- lock a holder of it waits for, since no holder takes a lock on `issues`, so it adds no deadlock
-- (20261203101732 gives the rule). Like the recompute, it refuses to run outside READ COMMITTED,
-- whose fresh snapshot after the lock is what lets it see the rows a recompute wrote; every write
-- of the server runs under READ COMMITTED.
--
-- The release before names its own columns of `priority_members` in every statement it sends, and
-- writes no row of it, so it serves beside these columns. A rollback to it leaves them, and its
-- writes still fire the triggers, which keep them.
--
-- Locks and pre-deploy census: the `alter table` adds nullable columns with no default, which
-- writes the catalog alone and reads and rewrites no row, and the rest are `create function`, so
-- the census exempts the migration from `pgmigrate.CensusTableLimit`. It holds `priority_members`
-- ACCESS EXCLUSIVE for the catalog write alone, under a 500ms `lock_timeout` shorter than
-- `deadlock_timeout`, and locks no other existing table: a write of `issues` or `priority_tuples`
-- reaches `priority_members` only at its commit, after the locks of its own table, so a migration
-- that also locked `issues` would wait for a writer that waits for it. The triggers are therefore
-- 20261205102001's, a migration of its own.
set local lock_timeout = '500ms';

alter table priority_members
  add column project_key text,
  add column status text,
  add column closed_at timestamptz,
  add column claimed boolean,
  add column last_seq integer,
  add column last_event_at timestamptz,
  add column last_event_at_seq bigint;

-- priority_members_recompute is 20261203101732's, with the insert taking the seven values of each
-- row's issue: the membership it computes is the same, read the same way under the same lock.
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
  insert into public.priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
                                       last_seq, last_event_at, last_event_at_seq)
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
         i.last_event_at_seq
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  join public.issues i on i.key = a.issue_key
  group by s.priority_id, a.issue_key, i.key;
end $$;

-- issues_priority_members_delete deletes the rows of the issue the delete that fired it removed,
-- under the table's lock, as the other functions of the triggers on issues write theirs.
create or replace function issues_priority_members_delete() returns trigger language plpgsql as $$
declare
  v_isolation text;
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'issues_priority_members_delete requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss the rows a recompute wrote while it waited on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  perform public.priority_members_lock();
  delete from public.priority_members where issue_key = old.key;
  return null;
end $$;

-- issues_priority_members_fields writes the issue's four fields, as the update that fired it left
-- them, onto its rows, under the table's lock, as issues_priority_members_pair writes the pair.
create or replace function issues_priority_members_fields() returns trigger language plpgsql as $$
declare
  v_isolation text;
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'issues_priority_members_fields requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss the rows a recompute wrote while it waited on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  perform public.priority_members_lock();
  update public.priority_members
  set project_key = new.project_key,
      status = new.status,
      closed_at = new.closed_at,
      claimed = new.claimed_by is not null
  where issue_key = new.key
    and (project_key, status, closed_at, claimed)
        is distinct from (new.project_key, new.status, new.closed_at, new.claimed_by is not null);
  return null;
end $$;

-- issues_priority_members_pair writes the issue's last_seq and newest-event pair, as the update
-- that fired it left them, onto its rows, under the table's lock (the header says why).
create or replace function issues_priority_members_pair() returns trigger language plpgsql as $$
declare
  v_isolation text;
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'issues_priority_members_pair requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss the rows a recompute wrote while it waited on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  perform public.priority_members_lock();
  update public.priority_members
  set last_seq = new.last_seq,
      last_event_at = new.last_event_at,
      last_event_at_seq = new.last_event_at_seq
  where issue_key = new.key
    and (last_seq, last_event_at, last_event_at_seq)
        is distinct from (new.last_seq, new.last_event_at, new.last_event_at_seq);
  return null;
end $$;
