-- 20270102040001_message_deliveries_role_sends.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the columns.
alter table message_deliveries
    drop column holder_epoch,
    drop column role_send_ended,
    drop column publication_number,
    drop column payload_left_out;

delete from schema_migrations where version = 20270102040001;
