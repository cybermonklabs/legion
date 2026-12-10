-- 20261210080924_server_process_mergeable_barriers.up.sql — exact cutoffs of live print processes.
--
-- server_processes supplies admission, heartbeat and deregistration. A print-enabled Instance
-- registers its boot's database-clock cutoff here in the same admission transaction.
-- Off processes have no row. A lapsed registration rejoins with the same Instance and cutoff.
--
-- No foreign key: like the process feature registrations, this takes no lock on the registry
-- that every page reads. Deregistration and prune remove this row with the registry row.
-- A prune from an older release may leave an orphan, ignored by the live join and removed by
-- the current prune. Old releases ignore this table. No row is scanned, refused or rewritten.
-- The census answers 0. Rollback leaves the table in place and retains the separate off-first rollout.
create table server_process_mergeable_barriers (
    instance uuid primary key,
    read_since timestamptz not null
);
