-- 20261218171511_priority_members_chain_fill.up.sql — the single progress row for the batched
-- boot fill of the chains 20261218171509 stores on `priority_members`
-- (store.PriorityMembersChainFill).
--
-- 20261218171509 made `priority_members_recompute` write each row's chain, and 20261218171510
-- recomputes a moved issue's subtree. A row written before them holds its chain null, or as it
-- was before a project move that fired no trigger; the fill recomputes every issue's rows once,
-- through the recompute, so each takes its chain. It is a progress row of its own, beside the
-- other fills' of `priority_members`, so a deployment whose membership and fields are filled keeps
-- its record of them while this fill runs: the priorities read walks until this row reads done,
-- and reads `priority_members` after that (api/priority_queries.go, priorityMembersChainFilled).
--
-- Why this progress table is its own migration after 20261218171509 and 20261218171510:
-- `migration_xid` records `pg_current_xact_id()` of this migration, which runs in a transaction
-- strictly after both committed, so a recompute that ran the function before 20261218171509, and
-- a project move that fired no trigger, took its transaction id before then. The fill waits until
-- `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before its first batch, so every such
-- transaction has ended and its rows are visible to the fill. This migration touches only the new
-- table `priority_members_chain_fill` and locks no existing table.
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
