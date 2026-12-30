-- 20261229120003_event_recipients_publication_number.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the columns.
alter table event_recipients
    drop column publication_number,
    drop column publication_number_from,
    drop column payload_left_out;

delete from schema_migrations where version = 20261229120003;
