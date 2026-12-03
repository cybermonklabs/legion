-- 20261203101733_priority_members_fill.up.sql — the single progress row for the batched boot fill
-- of `priority_members` (store.FillPriorityMembers).
--
-- Migration 20261203101732 created `priority_members` and installed the deferred constraint
-- triggers on `issues` and `priority_tuples`, filling nothing. Every write that started after
-- 20261203101732 committed fires those triggers; rows written before it, and writes from
-- transactions that started before 20261203101732 committed, are filled once by
-- `store.FillPriorityMembers`.
--
-- Why this progress table is its own migration after 20261203101732:
--   1. Transaction ordering: `migration_xid` records `pg_current_xact_id()` of this migration,
--      which runs in a transaction strictly after 20261203101732 committed. Every write that could
--      have missed the triggers took its transaction id before 20261203101732 committed and
--      therefore strictly before `migration_xid`. Waiting until
--      `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before filling guarantees every
--      such transaction has ended before the first fill batch reads any row. In a single migration,
--      a concurrent writer could acquire an xid after the migration's own xid and before its
--      commit, miss the trigger, and not be waited for.
--   2. Pre-deploy census exemption: keeping the `insert` of this singleton row out of
--      20261203101732 leaves 20261203101732 made purely of catalog-only statements (`set`,
--      `create table`, `create index`, `create function`, `create trigger`), so the census exempts
--      its locks on `issues` and `priority_tuples` from `pgmigrate.CensusTableLimit`. This
--      migration touches only the new table `priority_members_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits; reads keep the recursive walk until
-- `done` reads true.
create table priority_members_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fill (migration_xid) values (pg_current_xact_id());
