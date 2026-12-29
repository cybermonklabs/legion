-- 20261223090101_event_recipients_truncated.up.sql
--
-- Keeps 20261223090100's event_recipients, event_recipients_written and event_recipients_catch_up
-- in step with events when events lose rows, as 20261204124951 keeps issue_sessions. The three
-- tables hold event ids and no foreign key reaches them, so a `truncate events restart identity`,
-- which Go tests run, or a `delete from events` with the sequence restarted, which e2e/reset.ts and
-- textversions' tests run, would otherwise leave marks and rows that name the new log's events,
-- and a mark left at an id would refuse the new log's append of that id.
--
-- event_recipients_truncated, a statement trigger after truncate on events, empties the three
-- tables. event_recipients_deleted, a row trigger after delete on events, deletes the deleted
-- event's mark and rows. No production path deletes an event or truncates events, so neither
-- fires there. Each function names its tables with public, since a data-only restore runs with an
-- empty search_path.
--
-- This migration has only create function and create trigger statements, and reads no row of
-- events. Each create trigger takes SHARE ROW EXCLUSIVE on events, under the runner's lock_timeout,
-- waiting only for in-flight writers of events; no read waits. The release before this one writes
-- none of the three tables. Rolling back past it is an image rollback alone; the .down.sql drops
-- the triggers and their functions.
create function event_recipients_truncated() returns trigger language plpgsql as $$
begin
  delete from public.event_recipients;
  delete from public.event_recipients_written;
  delete from public.event_recipients_catch_up;
  return null;
end;
$$;

create function event_recipients_deleted() returns trigger language plpgsql as $$
begin
  delete from public.event_recipients where event_id = old.id;
  delete from public.event_recipients_written where event_id = old.id;
  return null;
end;
$$;

create trigger event_recipients_truncated
  after truncate on events
  for each statement
  execute function event_recipients_truncated();

create trigger event_recipients_deleted
  after delete on events
  for each row
  execute function event_recipients_deleted();

create function public.control_marks_every_event() returns trigger
language plpgsql
set search_path = pg_catalog, public
as $$
begin
  insert into public.event_recipients_written (event_id) values (new.id) on conflict do nothing;
  return null;
end;
$$;

create trigger control_marks_every_event
  after insert on public.events
  for each row execute function public.control_marks_every_event();
