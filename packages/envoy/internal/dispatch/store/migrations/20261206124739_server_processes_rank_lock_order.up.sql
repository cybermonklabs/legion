-- 20261206124739_server_processes_rank_lock_order.up.sql
-- Records which order of advisory locks each registered server process (migration 0135,
-- internal/dispatch/processes) takes an issue write's locks in, so a process of the build that
-- moves an issue between equal neighbours of several projects knows while a process of an earlier
-- build serves the same database.
--
-- rank_lock_order 1 records owner locks before board rank locks (processes.RankLockOrder).
-- 0, the default, records no order. EarlierRankLockOrder is the early rollout refusal:
-- a live row at 0 causes 409 RANK_CONTENDED before any lock on an equal-rank move.
-- The probe is not the lock-safety guarantee: an older process can register later or serve
-- with a lapsed heartbeat.
--
-- One column with a constant default: Postgres records the default in the catalog and rewrites no
-- row, so the ALTER takes ACCESS EXCLUSIVE on server_processes only for the catalog write. The
-- release before this one names its columns in every insert and select it makes on the table, so
-- it neither reads nor writes this one and its rows read 0, which is what a rolling update requires
-- of a migration (cmd/dispatch/README.md, "Database migrations").
alter table server_processes
  add column rank_lock_order integer not null default 0;
