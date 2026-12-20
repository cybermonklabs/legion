-- 20261220225448_event_recipients_truncated.down.sql
--
-- The rollback an operator runs by hand, once the image is rolled back past the release that
-- carries 20261220225448, and before 20261220225447_event_recipients.down.sql drops the tables
-- these triggers write. It drops the two triggers and their functions and deletes the migration's
-- version row, so the next boot of a release that carries it creates them again.
drop trigger event_recipients_deleted on events;
drop trigger event_recipients_truncated on events;
drop function event_recipients_deleted();
drop function event_recipients_truncated();
delete from schema_migrations where version = 20261220225448;
