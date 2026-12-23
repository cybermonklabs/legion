-- Outbox topic sends need a private value and a recorded ID form so retries and takeovers use
-- the same ID. A value has no column default: an earlier build's insert must remain valueless,
-- and adding the nullable columns must not rewrite the event log. The checks are NOT VALID so
-- adding them scans no existing event. Form 1 is the bus-derived ID; form 2 needs a stored value.
-- Before this migration runs, the actual reader-grant Job must complete successfully with
-- events.message_id_value excluded from the read-only database login's grants. Successful
-- deployment-program apply alone does not prove that restriction is effective.
--
-- A cutoff and its time belong together. The singleton starts without either, so no event uses
-- the new form until a publisher takeover or a fleet agreement records the cutoff.
--
-- A hold names the build only while build_holder equals holder. An earlier build updates holder
-- without updating build_holder, so its takeover stops naming that build without a trigger.
-- The feature registration has no foreign key: a key would lock server_processes while the
-- earlier release reads and heartbeats it. Admission and cleanup write both rows together, and
-- readers ignore a feature row without a live process row.
--
-- The earlier release reads and writes its existing schema unchanged. Roll back the image
-- without running SQL to preserve retry metadata. To remove the added schema, first stop every
-- process that uses it, then run the paired down file with
-- psql -v ON_ERROR_STOP=1 --single-transaction -f 20261223193841_message_id_values.down.sql.
-- The down file discards the metadata and its migration record; a later migrate adds it again.

alter table events
  add column message_id_value uuid,
  -- The form is a two-value enum, not a counter.
  -- squawk-ignore prefer-bigint-over-smallint
  add column message_id_form smallint,
  add constraint events_message_id_form_check
    check (message_id_form in (1, 2)) not valid,
  add constraint events_message_id_new_value_check
    check (message_id_form is distinct from 2 or message_id_value is not null) not valid;

alter table duty_holds add column build_holder uuid;

create table outbox_message_id_state (
  id boolean primary key default true check (id),
  event_cutoff bigint,
  cutoff_at timestamptz,
  constraint outbox_message_id_state_cutoff_check
    check ((event_cutoff is null) = (cutoff_at is null))
);

insert into outbox_message_id_state default values;

create table server_process_message_id_forms (
  instance uuid primary key
);
