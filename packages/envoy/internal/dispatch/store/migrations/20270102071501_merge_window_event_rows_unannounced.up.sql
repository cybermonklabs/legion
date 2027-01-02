-- 20270102071501_merge_window_event_rows_unannounced.up.sql: a row of merge_window_dispatch_changes that is written in the
-- commit of its event notifies no evaluator of the merge window.
--
-- A commit that notifies holds one lock of the whole PostgreSQL instance until its WAL is flushed. The event of such a row
-- wakes the evaluator itself: each server reads how far the event log has come 8 times a second (events.LogWaker), and the
-- release before does so too. merge_window_event_rows gives the row the event's id as source_id and its created_at as
-- changed_at, so the row is silent only where an event has both. Each other row still notifies: a design gate's change, a
-- change of an issue's role holders, a workflow's step, and a row that a later writer adds with no event. One such row in a
-- statement is enough. The rows themselves stay as they were.
--
-- The function reads events by its primary key and with the rights of its caller. An event that a row policy hides from the
-- caller does not count, so its row notifies where it need not. The limit of 18 digits keeps the cast to bigint from failing.
--
-- CREATE OR REPLACE TRIGGER takes SHARE ROW EXCLUSIVE on merge_window_dispatch_changes, which holds back its writers and no
-- reader. The timeout bounds the wait for that lock.
set local lock_timeout = '1s';

create function public.merge_window_dispatch_changes_notify() returns trigger
language plpgsql as $$
begin
  if exists (
    select from changed
    where not exists (
      select from public.events event
      where event.id = case when changed.source_id ~ '^[0-9]{1,18}$' then changed.source_id::bigint end
        and event.created_at = changed.changed_at
    )
  ) then
    perform pg_notify('dispatch_merge_window', '');
  end if;
  return null;
end $$;
revoke execute on function public.merge_window_dispatch_changes_notify() from public;

create or replace trigger merge_window_dispatch_changes_notify after insert on public.merge_window_dispatch_changes
  referencing new table as changed for each statement execute function public.merge_window_dispatch_changes_notify();
