-- Drops the stops, their record, their fences and the sends under them. A merge bot that reads the
-- tables then lands nothing, since it cannot read whether a stop stands, so run this only once no
-- process serves a build with 20270101144900. The next boot of such a build makes the tables again,
-- empty, so this file deletes that row.
drop table public.merge_bot_operator_stop_sends;
drop table public.merge_bot_operator_stop_fences;
drop table public.merge_bot_operator_stops;
delete from schema_migrations where version = 20270101144900;
