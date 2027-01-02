-- 20270102071200_event_recipients_truncate.up.sql
-- A truncate of events empties the two tables that hold what its writes recorded of their recipients.
-- No program reads or writes event_recipients_catch_up, so the truncate leaves that table alone.
-- Only the function's body changes: the trigger on events stays as it is, and no table is locked.
create or replace function public.event_recipients_truncated() returns trigger
    language plpgsql
    as $$
begin
  delete from public.event_recipients;
  delete from public.event_recipients_written;
  return null;
end;
$$;
