-- Drops the stops, their record, their fences, the sends under them and the process protocol.
-- A merge bot that depends on the tables cannot check the stop after rollback. Run this only
-- once no process serves a build with 20270101144900, and remove its migration record.
drop table public.server_process_merge_bot_stop_protocols;
drop table public.merge_bot_operator_stop_sends;
drop table public.merge_bot_operator_stop_fences;
drop table public.merge_bot_operator_stops;
delete from schema_migrations where version = 20270101144900;
