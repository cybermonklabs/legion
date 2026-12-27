-- Run only after every metadata-using process has stopped. Dropping the companion's foreign key
-- takes ACCESS EXCLUSIVE on events, so this is not an online rollback route. An image rollback
-- preserves the companion, its private values and recorded forms.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f
-- 20261223233630_message_id_values.down.sql so a failure leaves the schema and version unchanged.
-- Deleting the version lets a later migrate recreate the schema with an unset cutoff.
-- duty_holds.build_holder stays: 20261223233629_duty_holds_build_holder.down.sql drops it.
drop table event_message_ids;

drop table outbox_message_id_state;
drop table server_process_message_id_forms;

delete from schema_migrations where version = 20261223233630;
