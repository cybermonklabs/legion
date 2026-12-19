-- 20261218191512_issue_external_links_history_fill.up.sql
--
-- The progress row of the background fill of 20261214100003's issue_external_links_history: the
-- fill, store.RunHistoryFills, writes the row of each event stored before 20261214100103's trigger,
-- range by range while the server serves, and records its place here. This migration copies no
-- event and writes no history row, so the time of a deploy does not grow with the event log.
--
-- Why this progress table is its own migration after 20261214100103's trigger, as
-- 20261205103102 is after the triggers of issue_resolved:
--   1. Transaction ordering: migration_xid records pg_current_xact_id() of this migration, which
--      runs in a transaction strictly after the trigger's committed. Every write that could have
--      missed the trigger took its transaction id before that commit, and so before migration_xid;
--      the fill waits until pg_snapshot_xmin(pg_current_snapshot()) is past migration_xid, so every
--      such write has ended and is visible to it.
--   2. The fill's end: end_id is the newest id of events once the trigger has committed. An insert
--      into events takes ROW EXCLUSIVE on it before it draws an id (events/horizon.go), and the
--      trigger's create trigger waited for that lock, so every event with an id above end_id fired
--      the trigger, and the fill walks the ids up to end_id alone.
--   3. The trigger's migration holds only its create function and its create trigger, which lock
--      events for their own short time. This one reads the newest id of events under ACCESS SHARE
--      and touches its own table alone.
--
-- end_id is 0 and done is true where events holds no row, so a database migrated on an empty log
-- owes no fill. cursor is the last id the fill has written through; done stays false until the
-- range that reaches end_id commits, and until a process reads it true, that process's reads of
-- issue_external_links at a cut keep the payload derivation (store.HistoryGate). rest_until is the
-- time before which no range starts: each range sets it to its end plus its own time. passed_at
-- and passed_id record the last event the fill could not write and passed over, staying owed.
-- A range that writes that event clears both.
--
-- The fills run one at a time, in the order of their migrations. Each range is one short
-- transaction that takes this row for update skip locked, writes the rows of at most 10,000 ids
-- under a 30 s statement timeout and moves the cursor; a process that finds the row held rests
-- rather than waits. A range whose write fails runs again at half its width, down to one id,
-- unless it lost its connection, which runs it again whole.
-- The fill logs `dispatch: the issue_external_links history fill began`, `... is filling` every
-- 30 s and `... finished`; where it has to, `... is waiting for transactions older than the
-- migration`, `... has nothing to do: every event stored before its trigger has its row`,
-- `... lost its connection in a range, which runs again` (WARN), `... failed a range, which
-- runs again at half its width` (WARN) and `... cannot write an event, so it stays owed and
-- the next fill runs` (ERROR).
-- If a statement outside a range's write fails, the fills log `dispatch: the history fills failed
-- outside a range's write; they run again` (ERROR) and run again 30 s later.
--
-- A rollback to the release before leaves the history, its trigger and this progress row in
-- place: that release reads no history, its writes still fire the trigger, and a fill the
-- rollback cut short resumes from its cursor once a release that runs the fill boots again.
create table public.issue_external_links_history_fill (
  singleton boolean primary key default true check (singleton),
  migration_xid xid8 not null,
  end_id bigint not null,
  cursor bigint not null default 0,
  done boolean not null,
  rest_until timestamptz,
  passed_at timestamptz,
  passed_id bigint,
  completed_at timestamptz
);

insert into public.issue_external_links_history_fill (migration_xid, end_id, done, completed_at)
select pg_current_xact_id(), coalesce(max(id), 0), max(id) is null, case when max(id) is null then now() end
from public.events;
