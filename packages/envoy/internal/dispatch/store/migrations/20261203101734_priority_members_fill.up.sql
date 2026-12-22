-- replaces: 20261203101734_priority_members_fill.up.sql sha256:17d7b538712cc2abaa18dea39eefdd307cd689417a8a481f6f71c141a21ba975
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:39c75b84a3e78e9426f6e881abae5e663d8778777cbe3317d9d41d307191ff3d
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:61322da6e48155ebc6de1423e16f394b2d1e44e435e681ca9b668f01c37535b1
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:886ac2a3cdbc9532a2c8974322816a68a5ca6a406577f704c6f3d686e9a0eecd
--
-- 20261203101734_priority_members_fill.up.sql — the single progress row for the batched boot fill
-- of `priority_members` (store.FillPriorityMembers).
--
-- Migration 20261203101732 created `priority_members` and its deferred constraint triggers on
-- `issues`, and 20261203101733 its trigger on `priority_tuples`, filling nothing. Every write that
-- started after both committed fires those triggers; rows written before them, and writes from
-- transactions that started before them, are filled once by `store.FillPriorityMembers`.
--
-- Why this progress table is its own migration after 20261203101732 and 20261203101733:
--   1. Transaction ordering: `migration_xid` records `pg_current_xact_id()` of this migration,
--      which runs in a transaction strictly after both committed. Every write that could have
--      missed a trigger took its transaction id before that trigger's migration committed and
--      therefore strictly before `migration_xid`. Waiting until
--      `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before filling guarantees every
--      such transaction has ended before the first fill batch reads any row. In the trigger's own
--      migration, a concurrent writer could acquire an xid after the migration's own xid and before
--      its commit, miss the trigger, and not be waited for.
--   2. Catalog-only trigger migrations: with the progress row written here, 20261203101732 and
--      20261203101733 write no row and change only the catalog.
-- This migration touches only the new table `priority_members_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits; reads keep the recursive walk until
-- `done` reads true.
--
-- Membership model, trigger locks, reader cutover, census comparison and rollback:
-- 20261203101732_priority_members.up.sql.
--
-- `store.FillPriorityMembers` recomputes membership for issues and relations older than the
-- triggers. Every process starts it in the background at boot (`api.RunPriorityMembersFill`)
-- without a lease. Before the first batch it waits for `pg_snapshot_xmin(pg_current_snapshot())` to
-- pass `migration_xid`, so writes from before the triggers existed are visible. The wait is on
-- transaction IDs cluster-wide, so an older write transaction in a different database on the same
-- Postgres server can delay the fill until it ends.
--
-- Each batch starts a short transaction on the shared pool, takes `priority_members_lock` and locks
-- the progress row `for update`. It recomputes up to `store.PriorityMembersBatch` (500) issues
-- above the cursor in key order, moves the cursor and commits. A batch finding no issue left sets
-- `done`, so processes share the batches and stop when they see `done`.
--
-- The logs are `dispatch: the priority_members fill began` with cursor and batch size, `dispatch:
-- the priority_members fill is filling` every 30 s while it runs, and `dispatch: the
-- priority_members fill finished` with issue count, batch count and duration. A pass waiting for
-- older transactions logs `dispatch: the priority_members fill is waiting for transactions older
-- than the migration` once. A pass finding `done` logs `dispatch: the priority_members fill has
-- nothing to do: every issue stored before this release has its membership` and reads nothing else.
--
-- A failed pass logs at ERROR and retries after a jittered wait of about 30 s; if the progress row
-- is missing, that process stops retrying.
--
-- Reader cutover, census comparison and rollback are owned by
-- 20261203101732_priority_members.up.sql.

create table priority_members_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fill (migration_xid) values (pg_current_xact_id());
