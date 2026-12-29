-- 20261229120001_message_deliveries_role_sends.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the columns.
alter table message_deliveries
    drop column holder_epoch,
    drop column role_send_ended,
    drop column publication_number;

delete from schema_migrations where version = 20261229120001;
