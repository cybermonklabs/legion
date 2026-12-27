-- Outbox retries and takeovers must retain the same private value and recorded ID form.
-- Earlier builds insert only events, so their rows have no companion and keep the existing ID
-- form. This migration changes no event column, rewrites no event and backfills no companion.
-- Before table creation, both read logins must exclude event_message_ids.message_id_value and
-- have no unsafe default privileges. Superseded grant executors must be unable to restore access.
-- A completed replacement Job alone does not establish that protection.
--
-- A cutoff and its time belong together. The singleton starts without either, so no event uses
-- the new form until a publisher takeover or a fleet agreement records the cutoff.
--
-- The feature registration has no foreign key: a key would lock server_processes while the
-- earlier release reads and heartbeats it. Admission and cleanup write both rows together, and
-- readers ignore a feature row without a live process row.
--
-- Creating the companion's foreign key takes SHARE ROW EXCLUSIVE on events after the runner's
-- preliminary SHARE UPDATE EXCLUSIVE; reads continue, and writes wait within the runner's existing
-- lock and retry bounds. The lock lasts until migration commit, and this file takes none on
-- duty_holds: 20261223233629_duty_holds_build_holder alters that table in a transaction of its own
-- and says why no migration may hold both.
--
-- An image rollback preserves the companion, its private values and recorded forms.
-- Manual down requires every metadata-using process stopped and takes ACCESS EXCLUSIVE on
-- events when it drops the foreign key; it is not an online rollback route. Run the paired file
-- with psql -v ON_ERROR_STOP=1 --single-transaction -f
-- 20261223233630_message_id_values.down.sql. It discards metadata and the migration record.

create table event_message_ids (
  event_id bigint primary key references events(id) on delete cascade,
  message_id_value uuid not null,
  -- squawk-ignore prefer-bigint-over-smallint
  message_id_form smallint check (message_id_form in (1, 2))
);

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

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (event_id, message_id_form) on event_message_ids to dispatch_reader;
    grant select (id, event_cutoff, cutoff_at) on outbox_message_id_state to dispatch_reader;
    grant select (instance) on server_process_message_id_forms to dispatch_reader;
  end if;
end
$$;
