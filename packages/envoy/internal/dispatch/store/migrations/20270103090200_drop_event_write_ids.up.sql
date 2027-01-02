-- The unique index events_write_id refuses a repeated write, so the table that did it before goes. Where the index is missing or
-- not valid, a repeat would be stored twice, and this file changes nothing and fails.
--
-- The table points to events, so its drop takes ACCESS EXCLUSIVE on events too, for a catalog-only change. At each try the
-- migration first waits half a second at most for events alone, and then does not wait for the table that goes. So a read or
-- write of an event queues behind it for half a second at most, and the runner tries again where another transaction holds
-- either.
--
-- No .down.sql: a release at or above the rollback floor runs without the table.
set local lock_timeout = '500ms';
lock table public.events in access exclusive mode;
lock table public.event_write_ids in access exclusive mode nowait;
do $$
begin
  if not exists (select from pg_catalog.pg_index where indexrelid = to_regclass('public.events_write_id') and indisunique and indisvalid) then
    raise exception 'public.events_write_id is missing or not valid, and only event_write_ids refuses a repeated write then'
      using hint = 'Let the background index builds end, and run the migration again.';
  end if;
end $$;
-- legion-envoy-v@RELEASE@ stopped using event_write_ids.
-- squawk-ignore ban-drop-table
drop table public.event_write_ids;
drop function public.event_write_ids_row_security_stamp();
-- No release knows the table's row in key_fills from here on, so none would end it once a restore had opened it.
delete from public.key_fills where table_name = 'event_write_ids';
