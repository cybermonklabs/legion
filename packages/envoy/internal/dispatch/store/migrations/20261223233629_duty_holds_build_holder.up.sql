-- A hold names the build only while build_holder equals holder. An earlier build updates holder
-- without updating build_holder, so its takeover stops naming that build without a trigger.
--
-- This file alters duty_holds alone. A relay's settlement appends its event and then locks the
-- publisher hold's row for share in one transaction, so a migration that held duty_holds while it
-- waited for events would deadlock with it (40P01), and the runner retries only a lock timeout
-- (55P03). 20261223233630_message_id_values takes the events lock in a transaction of its own.
--
-- A nullable column with no default rewrites no row and holds ACCESS EXCLUSIVE on duty_holds only
-- for the catalog write and the commit.
--
-- An image rollback keeps the column. Manual down requires every process that names build_holder
-- stopped. Run the paired file with psql -v ON_ERROR_STOP=1 --single-transaction -f
-- 20261223233629_duty_holds_build_holder.down.sql. It discards the build each hold names and the
-- migration record.

alter table duty_holds add column build_holder uuid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (build_holder) on duty_holds to dispatch_reader;
  end if;
end
$$;
