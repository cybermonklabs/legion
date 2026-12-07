-- 20261207080702_priority_members_chain_fill.up.sql — the single progress row for the batched
-- boot fill of the chains 20261207080700 stores on `priority_members`
-- (store.PriorityMembersChainFill).
--
-- 20261207080700 made `priority_members_recompute` write each row's chain, and 20261207080701
-- recomputes a moved issue's subtree. A row written before them holds its chain null, or as it
-- was before a project move that fired no trigger; the fill recomputes every issue's rows once,
-- through the recompute, so each takes its chain. It is a progress row of its own, beside
-- `priority_members_fill`'s and `priority_members_fields_fill`'s, so a deployment whose membership
-- and fields are filled keeps its record of them while this fill runs: the priorities read walks
-- until this row reads done, and reads `priority_members` after that (api/priority_queries.go).
--
-- Why this progress table is its own migration after 20261207080700 and 20261207080701, as
-- 20261206010102 is after the fields' two migrations: `migration_xid` records
-- `pg_current_xact_id()` of this migration, which runs in a transaction strictly after both
-- committed, so a recompute that ran 20261206010100's function, and a project move that fired no
-- trigger, took its transaction id before then. The fill waits until
-- `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before its first batch, so every such
-- transaction has ended and its rows are visible to the fill. Keeping the insert of this row out
-- of the two other migrations also leaves them catalog-only, so the census exempts their locks.
-- This migration touches only the new table `priority_members_chain_fill` and locks no existing
-- table.
--
-- `cursor` is the last `issues.key` the fill wrote in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits.
create table public.priority_members_chain_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into public.priority_members_chain_fill (migration_xid) values (pg_current_xact_id());
