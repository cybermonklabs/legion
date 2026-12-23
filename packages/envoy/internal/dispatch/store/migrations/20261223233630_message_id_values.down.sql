-- Run only after every process that uses the message ID metadata has stopped. An image rollback
-- alone keeps retry metadata; removing it loses the recorded forms and the private row values.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f
-- 20261223233630_message_id_values.down.sql so a failure leaves the schema and version unchanged.
-- Deleting the version lets a later migrate recreate the schema with an unset cutoff.
alter table events
  drop constraint events_message_id_form_check,
  drop constraint events_message_id_new_value_check,
  drop column message_id_form,
  drop column message_id_value;

alter table duty_holds drop column build_holder;

drop table outbox_message_id_state;
drop table server_process_message_id_forms;

delete from schema_migrations where version = 20261223233630;
