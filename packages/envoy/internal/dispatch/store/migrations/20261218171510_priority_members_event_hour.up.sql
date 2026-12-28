-- 20261218171510_priority_members_event_hour.up.sql — the hour of each member issue's newest event,
-- stored on each row of `priority_members` (20261203101732), and the trigger that keeps it.
--
-- GET /api/v1/priorities dates each live priority by the newest event under it. Every event of an
-- issue moves last_seq, last_event_at and last_event_at_seq on each of its rows, so an index that
-- names one of the three, as a key, an included column or in its predicate, takes an entry at every
-- event, and no such update of the row is heap-only: it writes an entry too into each other index of
-- the table whose predicate the new row meets. The hour changes only where the newest time falls in
-- another hour, so an index on it
-- (20261218171514) lets the update of another event in the same hour be heap-only, where the new
-- version of the row fits on its page, and the read takes the newest time from the rows of the
-- newest hour alone (priorityReadQuery in internal/dispatch/api/priority_queries.go).
--
-- `newest_event_hour` is the start of the UTC hour of last_event_at where the stored pair names the
-- row's last_seq (last_event_at_seq = last_seq), and null in every other row: one of an issue with
-- no event, one whose pair an append by a release before 20261125143901 left behind, during a roll
-- or after a rollback, and one written before this migration, until 20261218171511 fills it. The
-- read takes the time of a row with no hour from the issue's event of last_seq, so its answer is
-- the same before, during and after that fill.
--
-- The trigger is a `before` row trigger on `priority_members` itself, so it covers each writer of
-- the table, whichever release's write fired it: priority_members_recompute's insert and
-- issues_priority_members_pair's update (20261206010100). It fires for an update that names one of
-- the three columns and reads no table. Like each function that keeps the table, it runs as its
-- owner with its search_path pinned, and grants EXECUTE to no PUBLIC (20261218171509).
--
-- The column is plain rather than `generated always as … stored`, which rewrites the table: a
-- repeatable-read transaction that began before a rewrite and reaches the table after it reads no
-- row of it, as the issue list's, the Inbox's and a pg_dump's can.
--
-- The release before names its own columns in every statement it sends and writes no row of the
-- table itself, so it serves beside this column. A rollback to it leaves the column and the trigger,
-- which keeps it.
--
-- Locks: the `alter table` adds a nullable column with no default, which writes the catalog alone,
-- and `create trigger` reads no row. The `alter table` holds `priority_members` ACCESS EXCLUSIVE until
-- this migration commits, waiting for it at most `lock_timeout`, shorter than `deadlock_timeout`; no
-- other table is locked. The fill is a migration of its own, so that lock ends before it.
set local lock_timeout = '500ms';

alter table public.priority_members add column newest_event_hour timestamptz;

create function public.priority_members_event_hour() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  new.newest_event_hour := case
    when new.last_seq > 0 and new.last_event_at_seq = new.last_seq
    then pg_catalog.date_bin('1 hour', new.last_event_at, timestamptz '2000-01-01 00:00:00+00')
  end;
  return new;
end $$;

revoke execute on function public.priority_members_event_hour() from public;

create trigger priority_members_event_hour
  before insert or update of last_seq, last_event_at, last_event_at_seq on public.priority_members
  for each row
  execute function public.priority_members_event_hour();
