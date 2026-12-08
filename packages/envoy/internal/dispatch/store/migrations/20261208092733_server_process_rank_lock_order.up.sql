-- 20261208092733_server_process_rank_lock_order.up.sql
-- Records each server process's rank lock order without touching server_processes (migration
-- 0135), which serving processes read and heartbeat throughout a rolling update. This table has
-- no foreign key, default or backfill, so its creation takes no lock on server_processes or any
-- other existing table.
--
-- rank_lock_order 1 records owner locks before board rank locks (processes.RankLockOrder).
-- A process with no registration row, or a row at 0, records no order. While its server_processes
-- row is live, EarlierRankLockOrder refuses an equal-rank move with 409 RANK_CONTENDED before
-- any lock. This is an early rollout refusal, not a lock-safety guarantee: an older process can
-- register later or serve with a lapsed heartbeat.
--
-- Admission writes this registration atomically with its server_processes row; deregistration
-- and prune delete it through the deleted parent in the same statement. Earlier builds write
-- only the parent row and need no change to keep serving beside this build.
create table server_process_rank_lock_order (
  instance uuid primary key,
  rank_lock_order integer not null
);
