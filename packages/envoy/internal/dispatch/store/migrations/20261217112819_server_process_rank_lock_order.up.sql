-- 20261217112819_server_process_rank_lock_order.up.sql
-- Records each server process's rank lock order in a registration table of its own, as
-- server_process_keyword_spec_vectors (20261202072449) records its fact, so this migration takes no
-- lock on server_processes, which every serving process reads and heartbeats through a roll.
-- The table has no foreign key, no default and no backfill, so its creation reads and locks no
-- existing table.
--
-- rank_lock_order 1 records a build that takes the owner locks of an issue write before it tries
-- the board rank keys of a move between equal neighbours (processes.RankLockOrder). A process with
-- no row, or a row at 0, is of an earlier build, which takes its project's rank lock before the
-- owner locks. While such a process's server_processes row is live, a move between equal
-- neighbours answers 409 RANK_CONTENDED before it takes any lock (processes.EarlierRankLockOrder).
-- That refusal ends with the roll; what keeps the two orders from a deadlock is that the equal
-- move only tries the rank keys and never waits for one while it holds owners (boardrank).
--
-- Admission writes the row in the statement that writes the server_processes row; deregistration
-- and the prune delete it in the statement that deletes that row. An earlier build writes only the
-- server_processes row and needs no change to serve beside this one.
create table server_process_rank_lock_order (
  instance uuid primary key,
  rank_lock_order integer not null
);
