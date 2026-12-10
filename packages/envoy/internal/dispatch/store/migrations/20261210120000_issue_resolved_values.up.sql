-- 20261210120000_issue_resolved_values.up.sql — copies on issue_resolved (20261205103100) of the
-- issue fields the priority orders and the grouped last-update orders of GET /api/v2/issues sort
-- by, and the functions of the two deferred writers that keep them and of the boot fill that
-- writes them for the rows stored before (INFRA-8202, plan "The stored sort values", in the lock
-- order INFRA-7305's architect agreed).
--
-- The copies, each nullable, which no existing row holds until the fill writes it:
--   - rank (collate "C", as issues.rank since 0049), created_at, project_key and status: the
--     issue's own, which writer 1, issues_issue_resolved_values, writes at the commit of each write
--     of issues that changes one of them (20261210120001's triggers);
--   - last_event_id: the issue's row of issue_last_event (20261203094524), null where the issue has
--     none, which writer 5, issue_last_event_issue_resolved, writes at the commit of each write of
--     that row (20261210120002's triggers): a rise, a fall (20261203094525's delete trigger lowers
--     the id when an issue's newest event goes) and a delete, which nulls the copy.
-- Each writer sets its own columns alone, so neither overwrites the other's copy, and neither is
-- in the column list or the `when` of a recompute trigger or of priority_members_mark_exclusive.
-- issue_resolved_recompute's insert names its own columns and its `do update set` list stays as
-- 20261208100000 wrote it, so it leaves every copy as it is and a row it inserts holds null copies
-- until writer 1's insert trigger, which fires after it in the same commit, fills them.
--
-- The lock order. Each writer is a deferred constraint trigger that takes the priority_members
-- key through priority_members_trigger_lock before it touches a row, in the mode #7266's stored
-- fields take it (shared, or exclusive where a twin marked the transaction), writes only the row of
-- the issue whose write fired it, and writes nothing where the copy already holds the value. No
-- function here updates issues or writes issue_last_event, and none takes `for share`. A
-- transaction waits on at most one row of issue_resolved through either writer:
-- issue_resolved_copy_lock keeps one first-write mark for both, the transaction-local setting
-- dispatch.issue_resolved_copy_waited, so the first row a transaction's copy write takes may wait
-- for its holder, and every later row is taken without a wait: a row another transaction holds
-- refuses the transaction with SQLSTATE 40001 and #6769's WRITE_CONFLICT message
-- ('priority_members_recompute: a target issue''s row is held by a write in flight'), which #6769's
-- API answers 503 WRITE_CONFLICT and #6820's runner runs again as a new attempt; this release
-- copies neither, so before they merge the refusal reaches its caller. The row's own transaction's
-- lock never refuses it. The later rows are taken `for no key update skip locked`, with a read of
-- whether the row exists where the lock took none, rather than `nowait` inside an exception block:
-- the block would run a subtransaction for each copied row, and a move between equal ranks, the
-- priority move of a large subtree's root or a seed's COPY writes thousands in one transaction. The
-- two forms refuse the same holders, `skip locked` also any that ended between the two reads.
--
-- The boot fill (store.FillIssueResolvedValues, a CursorFill whose progress row 20261210120003
-- creates) writes the copies of the rows stored before these columns: issue_resolved_values_fill
-- compares each batch's rows with their sources and, called with no keys, writes every row whose
-- copies are still owed (issue_resolved_values_owed).
--
-- An earlier release names its own columns of issue_resolved and calls issue_resolved_recompute
-- with its signature, so it serves beside these columns, and its writes of issues and of events
-- fire both writers. A rollback to it leaves the columns, the functions and the triggers, which go
-- on keeping the copies.
--
-- Locks and pre-deploy census: the `alter table` adds nullable columns with no default, which
-- writes the catalog alone and reads and rewrites no row, and the rest are `create function`, so
-- the census exempts the migration from pgmigrate.CensusTableLimit. It holds issue_resolved ACCESS
-- EXCLUSIVE for the catalog write alone, under a 500ms lock_timeout shorter than
-- deadlock_timeout, and locks no other existing table: a write of issues or of issue_last_event
-- reaches issue_resolved only at its commit, after the locks of its own table, so a migration that
-- also locked those tables would wait for a writer that waits for it. The triggers are therefore
-- 20261210120001's and 20261210120002's, one table each.
set local lock_timeout = '500ms';

alter table issue_resolved
  add column rank text collate "C",
  add column created_at timestamptz,
  add column project_key text,
  add column status text,
  add column last_event_id bigint;

-- issue_resolved_copy_lock takes p_key's row of issue_resolved for a copy writer (writer 1 or
-- writer 5) named p_function, as the agreed lock order has it: the transaction's first take waits
-- for the row's holder and sets the mark both writers read; every later take waits for no one,
-- and refuses the transaction with 40001 where another transaction holds the row. A key with no
-- row takes nothing. It is the one place either writer refuses, so its form is one function's:
--
--   - A later take is `for no key update skip locked`. A row the same transaction already holds
--     (its own recompute's, or an earlier copy write's) is never skipped, since a transaction's
--     own lock does not conflict with it, so a priority move whose descendants each get an
--     issue.updated, or a run of equal ranks it rewrites, refuses nothing beside no other writer.
--   - Where the take locked nothing, a plain read of the row with no lock clause says whether the
--     row exists; a row that exists was held by another transaction, and the function raises
--     serialization_failure (40001) with #6769's message for a recompute's refused target row and a
--     detail naming the writer and the issue.
--   - The holder may have ended between the two reads, which refuses a write that could have gone
--     on: such a refusal is a 40001 like any other, which #6820's runner runs again as a new attempt
--     of an API write, and which #6938's fill of issue_last_event (store.FillIssueLastEventIDs) runs
--     again as its batch.
create or replace function issue_resolved_copy_lock(p_function text, p_key text) returns void language plpgsql as $$
begin
  if coalesce(pg_catalog.current_setting('dispatch.issue_resolved_copy_waited', true), '') <> 'on' then
    perform pg_catalog.set_config('dispatch.issue_resolved_copy_waited', 'on', true);
    perform 1 from public.issue_resolved where issue_key = p_key for no key update;
    return;
  end if;
  perform 1 from public.issue_resolved where issue_key = p_key for no key update skip locked;
  if not found and exists (select 1 from public.issue_resolved where issue_key = p_key) then
    raise exception 'priority_members_recompute: a target issue''s row is held by a write in flight'
      using errcode = 'serialization_failure',
            detail = pg_catalog.format('%s found the issue_resolved row of %s held by another transaction after its transaction''s first copy write', p_function, p_key);
  end if;
end $$;

-- issues_issue_resolved_values is writer 1: after an insert of an issue, or an update that changes
-- its rank, created_at, project_key or status, it writes the four, as the write left them, onto the
-- issue's row of issue_resolved, which the insert's own recompute (issues_issue_resolved_insert,
-- whose name sorts before this trigger's) has inserted by then.
create or replace function issues_issue_resolved_values() returns trigger language plpgsql as $$
begin
  perform public.priority_members_trigger_lock('issues_issue_resolved_values', false);
  perform 1 from public.issue_resolved r
  where r.issue_key = new.key
    and (r.rank, r.created_at, r.project_key, r.status)
        is distinct from (new.rank, new.created_at, new.project_key, new.status);
  if not found then
    return null;
  end if;
  perform public.issue_resolved_copy_lock('issues_issue_resolved_values', new.key);
  update public.issue_resolved r
  set rank = new.rank, created_at = new.created_at, project_key = new.project_key, status = new.status
  where r.issue_key = new.key
    and (r.rank, r.created_at, r.project_key, r.status)
        is distinct from (new.rank, new.created_at, new.project_key, new.status);
  return null;
end $$;

-- issue_last_event_issue_resolved is writer 5: after an insert of an issue's row of
-- issue_last_event, an update that changes its last_event_id, up or down, or its delete, it writes
-- the row's last_event_id, or null for a delete, onto the issue's row of issue_resolved.
create or replace function issue_last_event_issue_resolved() returns trigger language plpgsql as $$
declare
  v_key text;
  v_last_event_id bigint;
begin
  if tg_op = 'DELETE' then
    v_key := old.key;
  else
    v_key := new.key;
    v_last_event_id := new.last_event_id;
  end if;
  perform public.priority_members_trigger_lock('issue_last_event_issue_resolved', false);
  perform 1 from public.issue_resolved r
  where r.issue_key = v_key and r.last_event_id is distinct from v_last_event_id;
  if not found then
    return null;
  end if;
  perform public.issue_resolved_copy_lock('issue_last_event_issue_resolved', v_key);
  update public.issue_resolved r
  set last_event_id = v_last_event_id
  where r.issue_key = v_key and r.last_event_id is distinct from v_last_event_id;
  return null;
end $$;

-- issue_resolved_values_owed answers whether the row of issue_resolved aliased r, beside the
-- issue's row of issue_last_event aliased l (null where it has none), still owes a copy the boot
-- fill writes: a null copy of the issue's own fields, whose sources are never null, or a null
-- last_event_id where issue_last_event holds a row. The fill's last batch writes every such row and
-- records itself done only where none is left (store.IssueResolvedValuesFill).
create or replace function issue_resolved_values_owed(r public.issue_resolved, l public.issue_last_event) returns boolean
language sql immutable as $$
  select r.rank is null or r.created_at is null or r.project_key is null or r.status is null
      or (r.last_event_id is null and l.key is not null)
$$;

-- issue_resolved_values_fill writes the copies of a batch of the boot fill, under the
-- priority_members key the batch holds exclusive: for p_keys, each row whose five copies differ
-- from its sources; for null, each row that still owes one (issue_resolved_values_owed). It takes
-- the rows it writes `for no key update`, in key order, before it writes them: under the exclusive
-- key no writer of issue_resolved holds one, so it waits on none. It locks no row of issues or of
-- issue_last_event, and answers how many rows it wrote.
create or replace function issue_resolved_values_fill(p_keys text[]) returns bigint language plpgsql as $$
declare
  v_written bigint;
begin
  if p_keys is null then
    perform 1
    from public.issue_resolved r
    left join public.issue_last_event l on l.key = r.issue_key
    where public.issue_resolved_values_owed(r, l)
    order by r.issue_key
    for no key update of r;
    update public.issue_resolved r
    set rank = i.rank, created_at = i.created_at, project_key = i.project_key, status = i.status,
        last_event_id = l.last_event_id
    from public.issues i
    left join public.issue_last_event l on l.key = i.key
    where i.key = r.issue_key
      and public.issue_resolved_values_owed(r, l);
  else
    perform 1
    from public.issue_resolved r
    join public.issues i on i.key = r.issue_key
    left join public.issue_last_event l on l.key = r.issue_key
    where r.issue_key = any(p_keys)
      and (r.rank, r.created_at, r.project_key, r.status, r.last_event_id)
          is distinct from (i.rank, i.created_at, i.project_key, i.status, l.last_event_id)
    order by r.issue_key
    for no key update of r;
    update public.issue_resolved r
    set rank = i.rank, created_at = i.created_at, project_key = i.project_key, status = i.status,
        last_event_id = l.last_event_id
    from public.issues i
    left join public.issue_last_event l on l.key = i.key
    where i.key = r.issue_key
      and r.issue_key = any(p_keys)
      and (r.rank, r.created_at, r.project_key, r.status, r.last_event_id)
          is distinct from (i.rank, i.created_at, i.project_key, i.status, l.last_event_id);
  end if;
  get diagnostics v_written = row_count;
  return v_written;
end $$;
