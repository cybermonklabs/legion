-- 20261117100001_delivery_changes_pending.up.sql
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:5d1762be7f6724a7c7c034817cb3b6f0310984613ab021f990e3a8680757641c
--
-- The delivery change log admits five more kinds, two of the Legion tables and three reserved for
-- eval tables, and gains the outbox the Legion tables' triggers record their changes in
-- (dispatch://INFRA-2915, dispatch://INFRA-2916, R10, R12, R19). Each Legion kind is logged by its
-- table's trigger into that outbox, and the drain moves the row into the change log, where 0100's
-- trigger logs a delivery row's write. An issue_facts change marks its project's Legion board for
-- a recompute, though the board reads none of those rows, and an issue_filings change marks no view
-- (api's deliveryView.touchedBy). The kinds:
--   issue_facts     a write of the stored per-issue Legion facts (20261117100000; its trigger is
--                   20261117100002's).
--   eval_readings, eval_versions and eval_days
--                   reserved for an eval's readings, the versions of its definitions and series,
--                   and its stored day rows. This release created none of those tables and had no
--                   trigger or writer that recorded these kinds.
--   issue_filings   a write of a stored filing (20261117100007; its trigger is 20261117100019's).
--                   None of the Legion facts consumer's writes of a filing moves an issue_facts
--                   row, so without a kind of their own no change would say that a filing day's
--                   input moved. At this release no view acted on the kind.
--
-- delivery_changes.kind carries its check inline, with no name of its own, so the check is dropped
-- by the name Postgres generated for it, delivery_changes_kind_check, and added again under that
-- name, listing 0100's five kinds and these five. The new list admits every kind the old one did,
-- so no stored row can fail it. It is added `not valid` all the same, as 20261102233625 adds its
-- widened check: a validated add reads every row of the table while it holds the table's ACCESS
-- EXCLUSIVE lock, where `not valid` changes the catalogue alone and still refuses every row written
-- or updated after it. Nothing validates it later: there is nothing to validate.
--
-- The outbox. Every insert into delivery_changes takes the advisory lock 6900 and holds it to its
-- commit, so a row's seq is allocated only after every row below it has committed or rolled back,
-- and a reader whose cursor stands at a seq never meets a row below it later: a reader's cursor
-- never skips a change row. The Legion writes are long (a facts pass writes a project's rows), and
-- to keep the lock order free of cycles a write that inserted its change rows into
-- delivery_changes would take 6900 first and hold it for the whole write: measured so, on the
-- eval write planned with this migration, a median 1.53 s at a correction of 1,400 readings,
-- which an intake statement waited out (632 ms median against 5 ms). So their change rows wait in
-- delivery_changes_pending instead, taking no lock, and only the drain takes 6900 for them, in one
-- short transaction of its own.
--
-- delivery_changes_pending holds its own id, a bigserial primary key, and the columns a
-- delivery_changes row takes besides its seq: kind, run_kind, repo, ref, t_old, t_new and at, set
-- by clock_timestamp() when the pending row is written. This migration's move kept that at;
-- 20261127133240's drain, which replaced it, inserts no at, so each moved row takes
-- delivery_changes' own clock_timestamp() default after the drain takes 6900. The
-- pending table's kinds are the five above: the two the Legion tables' triggers write and the
-- three reserved ones. Every other change
-- of the delivery intake is written into delivery_changes directly: pull_request, run, run_job and
-- session_group, and the settings change of a delivery_settings write, which logs it last, in its
-- one statement. Those writes are one statement each or transactions that take 6900 first or in
-- their last statement (delivery's lockChangesStatement). A run's jobs write
-- (delivery.UpsertRunJobs) is one statement now, the run row and every job, and a session group's
-- write takes 6900 after its reads and before its first write: 0100's header, which describes the
-- jobs write as two statements and the group write taking 6900 in the middle of its transaction,
-- stays as it shipped.
--
-- delivery_change_log_pending(kind, run_kind, repo, ref, t_old, t_new) inserts one pending row,
-- answers its id (the two Legion triggers discard it, calling it with `perform`), and notifies
-- 'delivery_changes', which Postgres delivers at the writer's commit. It takes no lock.
--
-- delivery_changes_drain(batch) moves up to batch committed pending rows, the lowest ids, into
-- delivery_changes and answers how many it moved. It reads first whether any row is pending and,
-- where none is, returns at once, taking no lock. Otherwise it takes 6900 and, in one statement,
-- deletes those pending rows and inserts them into delivery_changes in id order. This migration's
-- function kept each row's at; 20261127133240's, which replaced it, stamps each moved row from the
-- database clock under the lock instead. Where it moved any, it notifies 'delivery_changes', as
-- every insert into delivery_changes does at its commit. Its caller runs it as a statement of its
-- own (delivery.DrainPendingBatch, delivery's drainBatch rows a batch, and delivery.DrainPending,
-- again while a whole batch moved), so each call holds 6900 for one batch's statement and its
-- commit alone, whatever the burst: on the pod it was measured on, a batch of 1,000 answered in
-- up to 94 ms under load,
-- and 10,000 rows in one statement held 6900 118-328 ms. Each statement of the function reads a
-- snapshot taken when it starts, under read committed, so the move reads every row committed
-- before it took the lock: two drains take turns on the lock, the second finds the rows the first
-- deleted gone, and each pending row is moved exactly once. A pending row's id is drawn at its
-- insert, not its commit, so two writers can commit out of id order and a drain between their
-- commits moves the higher id first: seq follows the order the drains move rows in, not the
-- writers' commit order, and is allocated under the lock all the same, so no reader's cursor
-- skips a moved row either.
--
-- Who drains in the server: a Legion facts pass, every pending row, right after its commit; the
-- Delivery page's live hub, before each read of the log, while a page subscribes; and the
-- server's boot, once, before it serves. A pending row left by a writer killed between its commit
-- and its drain is moved by the next drain of any process, or else by the next process's boot
-- before it serves (delivery.DrainPending states the bound).
--
-- The release before this one writes none of the five kinds and never reads the outbox. This
-- migration locks
-- delivery_changes alone, for milliseconds (0073's reason): the outbox and the two functions are
-- new, and creating them locks no table that exists. It reads no row.
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:ebce374f3174ba1e82719cb80626ff8295c52412140bd0b87c54d93b4e13d6dd
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:7c3cb86513450e411a3b0a55baaa8b46bce75e71114d096979e93f6900c75f47
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:fe57b98bf805a2439618cfb47a21b77a8a569920012471a740947408b14be0b7
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:101001eb5a1970a044a82867ba1ec2fd7bee9cb36bf990b3b58d5b0484011d9d
--
-- This release added no trigger for the three eval kinds. The two statements dropping and
-- adding `delivery_changes_kind_check` run in one transaction, so other writers never see a missing
-- check. The tables' trigger functions call `delivery_change_log_pending`, which returns the
-- pending row's id as a `bigint`.
alter table delivery_changes drop constraint delivery_changes_kind_check;
alter table delivery_changes add constraint delivery_changes_kind_check check (
  kind in ('pull_request', 'run', 'run_job', 'session_group', 'settings', 'issue_facts',
           'eval_readings', 'eval_versions', 'eval_days', 'issue_filings')
) not valid;

create table delivery_changes_pending (
  id       bigserial primary key,
  at       timestamptz not null default clock_timestamp(),
  kind     text not null check (kind in ('issue_facts', 'eval_readings', 'eval_versions', 'eval_days', 'issue_filings')),
  run_kind text,
  repo     text,
  ref      text,
  t_old    timestamptz,
  t_new    timestamptz
);

create function delivery_change_log_pending(p_kind text, p_run_kind text, p_repo text, p_ref text, p_old timestamptz, p_new timestamptz)
returns bigint language plpgsql as $$
declare
  pending_id bigint;
begin
  insert into delivery_changes_pending (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new)
    returning id into pending_id;
  perform pg_notify('delivery_changes', '');
  return pending_id;
end $$;

create function delivery_changes_drain(p_batch integer) returns bigint language plpgsql as $$
declare
  moved bigint;
begin
  if not exists (select 1 from delivery_changes_pending) then
    return 0;
  end if;
  perform pg_advisory_xact_lock(6900, 0);
  with taken as (
    delete from delivery_changes_pending
    where id in (select id from delivery_changes_pending order by id limit p_batch)
    returning *
  )
  insert into delivery_changes (at, kind, run_kind, repo, ref, t_old, t_new)
  select at, kind, run_kind, repo, ref, t_old, t_new from taken order by id;
  get diagnostics moved = row_count;
  if moved > 0 then
    perform pg_notify('delivery_changes', '');
  end if;
  return moved;
end $$;
