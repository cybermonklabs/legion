-- replaces: 20261206010100_priority_members_fields.up.sql sha256:49c0357769b88ff54be7c31a1e10d6a6d84eb56023c212dba6f8183acb8741c0
-- 20261206010100_priority_members_fields.up.sql — the issue fields that GET /api/v1/priorities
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
-- until the fill whose progress row 20261206010102 creates writes them, and the read reads them
-- only once that fill has recorded itself done (api/priority_members_fill.go,
-- priorityMembersFieldsFilled).
--
-- The other functions here are those of the triggers 20261206010101 creates and of the lock they
-- take: `issues_priority_members_fields`, `issues_priority_members_pair` and
-- `issues_priority_members_delete`, which update the stored values of one issue's existing rows in
-- place or delete a deleted issue's rows and insert none; `priority_members_trigger_lock`, which
-- each of them and the recompute take the lock through, after a refusal of any isolation but
-- READ COMMITTED; and `priority_members_lock_shared`, the lock in shared mode unless the
-- transaction set `dispatch.priority_members_exclusive`, which the twins of 20261206010000 and
-- 20261206010101 set (priority_members_mark_exclusive, 20261206010000). Until 20261206010101
-- creates the triggers and makes `events_session_title` take the lock, the one function of this
-- migration a trigger calls is the recompute, which takes the lock exclusive as 20261203101732's
-- did, so no writer takes it shared. What each trigger writes, which mode of the lock each writer
-- takes and why no deadlock forms, at any stop of the deploy, is written once, in
-- internal/dispatch/store/migrations/20261206010101_priority_members_fields_trigger.up.sql, the lock commentary and the headers of 20261206010100 to
-- 20261206010103, of 20261206010000 and of the lock of priority_members.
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
-- 20261206010101's, a migration of its own.
--
-- Migrations `20261206010100_priority_members_fields`,
-- `20261206010101_priority_members_fields_trigger` and
-- `20261206010102_priority_members_fields_fill` store on each row of `priority_members` the values
-- of its issue that the priorities read counts, narrows and dates by:
-- `project_key`, `status`, `closed_at`, `claimed` (whether `claimed_by` is set), `last_seq`, and
-- the newest-event pair `last_event_at` and `last_event_at_seq`, the same on every row of one
-- issue.
-- `20261206010100` adds the seven as nullable columns, which writes the catalog alone and holds
-- `priority_members` `ACCESS EXCLUSIVE` for that write under a 500 ms `lock_timeout`, and replaces
-- `priority_members_recompute` so every row it writes takes the seven from its issue.
-- `20261206010101` creates three deferred constraint triggers on `issues`, under `SHARE ROW
-- EXCLUSIVE` on `issues` alone:
-- after an update that changes the project, the status, the close or whether the issue is claimed,
-- it writes the four onto that issue's own rows in place;
-- after an update that changes `last_seq` or the pair, which every event append makes whichever
-- build appends, it writes the three onto that issue's rows;
-- and after a delete of an issue, it deletes that issue's rows, since the table declares no
-- foreign key to `issues` (`TestADeletedIssueLeavesNoRowOfPriorityMembers`).
-- None inserts a row: `priority_members_recompute` stays the one writer that inserts rows.
-- Each firing runs at the commit of the write, in the order of the writes, so the last one writes
-- what the transaction leaves.
-- The same migration creates the immediate twins of the four triggers `20261203101732` and
-- `20261205103100` put on `issues`, and replaces `events_session_title` (`20261117100015`) by the
-- same function that first takes `priority_members_lock` as its three triggers take it; `create or
-- replace function` locks no table, so the migration still locks `issues` alone.
-- The lock commentary in 20261206010101_priority_members_fields_trigger.up.sql explains both.
-- `20261206010102` creates `priority_members_fields_fill`, the fill's one progress row, with its
-- own `migration_xid`.
-- The fill, `store.FillPriorityMembersFields`, run from boot in the background by
-- `api.RunPriorityMembersFieldsFill` with no lease, is store.FillPriorityMembers over its own
-- record:
-- it waits past `migration_xid`, then updates every issue's rows in place, in batches of 500 that
-- take the lock exclusive, where they hold other values than the issue's, which writes the seven
-- onto the rows stored before.
-- Its last batch, in the transaction that records it done, deletes every row whose issue is gone:
-- a row of an issue deleted before `20261206010101` created the delete trigger holds its values
-- null, and the read over the stored values, which reads the table with no join to `issues`, would
-- count it under no status (`TestTheFieldsFillDeletesTheRowsOfAnIssueGoneBeforeItsTriggers`,
-- `TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill`).
-- It logs `dispatch: the priority_members fields fill began`, `… is filling`, `… finished`, `… is
-- waiting for transactions older than the migration` and `… has nothing to do: every row stored
-- before this release has its issue's fields`.
-- Once both fills' records read `done`, the full read and the summary take the seven from the
-- table (`priorityReadQuery`, `prioritySummaryQuery`), probing `events_issue_key_seq_key` for an
-- issue whose stored pair does not name its event of `last_seq`, as the read over `issues` does;
-- until the fields' fill is done they send the read over `issues` that this release's predecessor
-- sends (`priorityReadIssuesQuery`, `prioritySummaryIssuesQuery`), and the three paths answer the
-- same bytes (`TestThePrioritiesReadAnswersAsTheMergeBaseAnswers`,
-- `TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns`).
-- `graphcensus.CensusPriorityMembers` compares the seven of each row with its issue's too,
-- printing `census: priority_members fields_differing=N` and each row that differs.
-- Each census answers `0`; a rollback leaves the columns, the functions and the triggers, which
-- keep the rows right whichever build writes.

set local lock_timeout = '500ms';

alter table priority_members
  add column project_key text,
  add column status text,
  add column closed_at timestamptz,
  add column claimed boolean,
  add column last_seq integer,
  add column last_event_at timestamptz,
  add column last_event_at_seq bigint;

-- priority_members_lock_shared takes priority_members_lock's advisory transaction lock, on the key
-- that function spells (20261203101732), in shared mode, or exclusive in a transaction a twin
-- trigger marked (priority_members_mark_exclusive, 20261206010000), whose later trigger takes it
-- exclusive.
create or replace function priority_members_lock_shared() returns void language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.priority_members_exclusive', true) = 'on' then
    perform public.priority_members_lock();
  else
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  end if;
end $$;

-- priority_members_trigger_lock is the lock as each function that writes priority_members from
-- issues takes it: it refuses any isolation but READ COMMITTED, whose fresh snapshot after the wait
-- is what shows the function the rows a writer committed while it waited, and then takes the lock
-- exclusive (p_exclusive) or as priority_members_lock_shared takes it. p_function names the caller
-- in the refusal.
create or replace function priority_members_trigger_lock(p_function text, p_exclusive boolean) returns void language plpgsql as $$
declare
  v_isolation text := pg_catalog.current_setting('transaction_isolation');
begin
  if v_isolation <> 'read committed' then
    raise exception
      '% requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss what a writer of priority_members committed while it waited on the advisory lock',
      p_function, v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  if p_exclusive then
    perform public.priority_members_lock();
  else
    perform public.priority_members_lock_shared();
  end if;
end $$;

-- priority_members_recompute is 20261203101732's, with the insert taking the seven values of each
-- row's issue: the membership it computes is the same, read the same way under the same lock,
-- which it takes exclusive.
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
-- under the table's lock in shared mode, as the other functions of the triggers on issues write
-- theirs.
create or replace function issues_priority_members_delete() returns trigger language plpgsql as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_delete', false);
  delete from public.priority_members where issue_key = old.key;
  return null;
end $$;

-- issues_priority_members_fields writes the issue's four fields, as the update that fired it left
-- them, onto its rows, under the table's lock in shared mode, as issues_priority_members_pair
-- writes the pair.
create or replace function issues_priority_members_fields() returns trigger language plpgsql as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_fields', false);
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
-- that fired it left them, onto its rows, under the table's lock in shared mode.
create or replace function issues_priority_members_pair() returns trigger language plpgsql as $$
begin
  perform public.priority_members_trigger_lock('issues_priority_members_pair', false);
  update public.priority_members
  set last_seq = new.last_seq,
      last_event_at = new.last_event_at,
      last_event_at_seq = new.last_event_at_seq
  where issue_key = new.key
    and (last_seq, last_event_at, last_event_at_seq)
        is distinct from (new.last_seq, new.last_event_at, new.last_event_at_seq);
  return null;
end $$;
