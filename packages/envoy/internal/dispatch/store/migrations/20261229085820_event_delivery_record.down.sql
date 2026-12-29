-- 20261229085820_event_delivery_record.down.sql
-- Run after 20261229093646_outbox_task_reconciliations.down.sql and before 20261229085819_event_delivery_state.down.sql.
-- No process of a release that carries these migrations may be serving.
drop function event_delivery_record(bigint, text, integer, double precision, timestamptz, text, text[], jsonb, boolean, text[], integer, boolean, boolean, boolean, text);
delete from schema_migrations where version = 20261229085820;
