-- Drops the stops and their record. A merge bot that reads the table then lands nothing, since it
-- cannot read whether a stop stands, so run this only once no process serves a build with
-- 20270101144900. The next boot of such a build makes the table again, empty, so this file deletes
-- that row.
drop table public.merge_bot_operator_stops;
delete from schema_migrations where version = 20270101144900;
