-- 20261221060000_server_process_batched_flush.up.sql
-- Records each server process that answers a document room flush naming several rooms in a
-- registration table of its own, as server_process_excerpts_owed_by_document (20261205112557)
-- records its fact, so this migration takes no lock on server_processes, which every serving
-- process reads and heartbeats through a roll. The table has no foreign key, no default and no
-- backfill, so its creation reads and locks no existing table.
--
-- A row records a build whose room sync answers a flush query that names several rooms once, when
-- every one of them it holds has stored what it applied. A process with no row is of an earlier
-- build, which answers a flush of one room alone and drops one that names several unanswered.
-- While such a process's server_processes row is live, a hold of several documents, as an issue's
-- close takes it, asks one flush for each document (processes.EarlierBatchedFlush).
--
-- Admission writes the row in the statement that writes the server_processes row; deregistration
-- and the prune delete it in the statement that deletes that row. An earlier build writes only the
-- server_processes row and needs no change to serve beside this one.
create table server_process_batched_flush (
  instance uuid primary key
);
