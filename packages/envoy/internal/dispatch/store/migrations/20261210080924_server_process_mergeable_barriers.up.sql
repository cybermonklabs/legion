-- 20261210080924_server_process_mergeable_barriers.up.sql — exact cutoffs of live print processes.
--
-- Reuse server_processes and its existing admission, heartbeat and deregistration. A print-enabled
-- Instance registers its boot's database-clock cutoff here in the same admission transaction.
-- Off processes have no row. A lapsed registration rejoins with the same Instance and cutoff.
-- No new heartbeat or liveness interval is introduced.
--
-- The reconcile selects against the greatest of its own cutoff and the newest cutoff joined to
-- a server_processes row whose heartbeat is inside processes.LiveWindow by the database clock.
-- The evaluator still uses only its own cutoff. Thus an earlier reconcile lease holder repairs
-- evidence for every live evaluator: C stable stale candidates take ceil(C/20) successful passes,
-- on the existing five-minute cadence. Dependency errors and fenced reads remain unknown.
--
-- No foreign key: like the existing process feature registrations, this takes no lock on the
-- registry that every page reads. New deregistration/prune remove this row with the registry row.
-- An older prune may leave an orphan, ignored by the live join and removed by a new prune.
-- Old releases ignore this table. No existing row is scanned, refused or rewritten. The census
-- answers 0. Rollback leaves the table in place and retains the separate off-first rollout.
create table server_process_mergeable_barriers (
    instance uuid primary key,
    read_since timestamptz not null
);
