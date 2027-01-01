-- replaces: 20261230231800_merge_window_repairs_read_owed.up.sql sha256:c30af95606b2b16ac7328b99e3fbb62f995c5cb84d4a3d921c455e30f868628a
-- Edited before any release ran it (legion-envoy-v76.0.0 holds no copy of this file): the edit adds
-- set local lock_timeout = '500ms', so a try waits at most 500 ms for a lock and holds the reads
-- and writes queued behind its ACCESS EXCLUSIVE request no longer; the runner tries again after
-- its pause. A database that ran the first text holds the same schema.
-- Whether this release or a later one wrote the row: true on each row this release writes, or
-- takes over. The release before upserts a repair with reason 'mergeable' on each open pull
-- request event whose mergeable answer it lacks, which nothing owes any more, and that upsert
-- replaces the reason of a row already there, a real one too, and adds a microsecond to its
-- owed_at, so neither field tells its rows from this release's. That release never names
-- read_owed: its insert leaves it false and its upsert keeps the value there.
-- The snapshot's owed time, which decides when a pull request is overdue and Not judged, takes a
-- row where read_owed or reason <> 'mergeable': a row only the release before wrote whose reason
-- is 'mergeable' never makes a pull request overdue. The repair pass (windowRepairsDue,
-- owedWindowRepairs) reads every row, since that reason can hide a real repair, and ends it after
-- a whole read. A repair this release owes over a row where not read_owed and reason =
-- 'mergeable' takes its own owed_at and reason; over any other row it keeps the row's owed_at, a
-- microsecond later, and its reason. Either way read_owed becomes true.
-- Rollout: a column with a constant default, which rewrites no row and keeps every insert and
-- upsert of the release before valid; that release never reads it. The catalog change holds
-- merge_window_repairs ACCESS EXCLUSIVE for its catalog write.
set local lock_timeout = '500ms';
alter table merge_window_repairs add column read_owed boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (read_owed) on public.merge_window_repairs to dispatch_reader;
  end if;
end
$$;
