-- 20261220225447_event_recipients.down.sql
--
-- The rollback an operator runs by hand, once the image is rolled back past the release that
-- carries 20261220225447, and after 20261220225448_event_recipients_truncated.down.sql, whose
-- triggers write these tables: the release before it reads none of them. It drops the three tables
-- and deletes the migration's version row, so the next boot of a release that carries it creates
-- them again. The marks and rows it drops are lost: an event with no mark is sent through the
-- outbox's lookups, as an older build's is, and that release's catch-up pass writes the rows of the
-- published events of a person's words again.
drop table event_recipients_catch_up;
drop table event_recipients_written;
drop table event_recipients;
delete from schema_migrations where version = 20261220225447;
