-- 20270102071501_merge_window_event_rows_unannounced.up.sql: a row of merge_window_dispatch_changes that records an event
-- notifies no evaluator of the merge window.
--
-- A commit that notifies holds one lock of the whole PostgreSQL instance until its WAL is flushed. Here the event wakes the
-- evaluator itself: each server reads how far the event log has come 8 times a second (events.LogWaker), and the release
-- before does so too. merge_window_event_rows gives its row the id of the event as source_id. A design gate's change, a
-- change of an issue's role holders and a workflow's step are no events. Their rows have another kind or source_id, and
-- still notify, with the events' rows beside them. The rows themselves stay as they were.
--
-- CREATE OR REPLACE TRIGGER takes SHARE ROW EXCLUSIVE on merge_window_dispatch_changes, which holds back its writers and no
-- reader. The timeout bounds the wait for that lock.
set local lock_timeout = '1s';

create function public.merge_window_dispatch_changes_notify() returns trigger
language plpgsql as $$
begin
  if exists (select from changed where kind = 'design_gate' or source_id !~ '^[0-9]+$') then
    perform pg_notify('dispatch_merge_window', '');
  end if;
  return null;
end $$;
revoke execute on function public.merge_window_dispatch_changes_notify() from public;

create or replace trigger merge_window_dispatch_changes_notify after insert on public.merge_window_dispatch_changes
  referencing new table as changed for each statement execute function public.merge_window_dispatch_changes_notify();
