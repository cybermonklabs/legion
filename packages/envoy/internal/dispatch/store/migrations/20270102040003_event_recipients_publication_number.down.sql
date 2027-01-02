-- 20270102040003_event_recipients_publication_number.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the columns.
alter table event_recipients
    drop column publication_number,
    drop column publication_number_from,
    drop column payload_left_out,
    drop column reached_holder;

delete from schema_migrations where version = 20270102040003;
