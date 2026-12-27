-- Run only after every process that names build_holder has stopped: its takes of a hold fail
-- without the column. Dropping the column takes ACCESS EXCLUSIVE on duty_holds, so this is not an
-- online rollback route. An image rollback keeps the column.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f
-- 20261223233629_duty_holds_build_holder.down.sql so a failure leaves the schema and version
-- unchanged. Deleting the version lets a later migrate add the column again, naming no build.
alter table duty_holds drop column build_holder;

delete from schema_migrations where version = 20261223233629;
