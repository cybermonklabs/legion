-- What loadgen continuation-writes needs of its database, one row naming each need it does not
-- meet. continuation-writes refuses the database before its first change where a row comes back,
-- and continuation-run.sh's copy_preflight reads this file beside the copy's own needs before
-- Dispatch boots on a copy. It reads default_transaction_read_only, not transaction_read_only, so
-- copy_preflight can run it in a read-only transaction.
-- The write phases run as a superuser, so the list names no right of a table, schema or
-- function: it names a session whose role (current_user) is a superuser, PostgreSQL 18, whose
-- pg_catalog holds every built-in function the write phases call, the server's settings, and
-- each function outside pg_catalog that the write phases' statements call, by the name and
-- argument types (oidvectortypes) PostgreSQL resolves the call to, in the schema that holds its
-- extension: an installed pg_walinspect must hold each of its own, whatever its version.
-- Before the boot the head's migrations have not run, so copy_preflight sets
-- continuation.preflight to before-boot, and a missing pg_walinspect counts as held, since
-- continuation-run.sh's measure_writes creates it after the boot, before continuation-writes
-- starts; there it must exist, and continuation-writes sets continuation.preflight to after-boot
-- on its own session, so a value a role, database or URL option gives credits nothing there.
with pending as (
  select coalesce(current_setting('continuation.preflight', true), '') = 'before-boot' as before_boot
), functions as (
  select f.source, f.name, f.arguments, e.oid is null as uninstalled,
         exists (select from pg_proc p
                  where p.pronamespace = e.extnamespace and p.proname = f.name
                    and oidvectortypes(p.proargtypes) = f.arguments) as found
    from (values
      ('pg_walinspect', 'pg_get_wal_block_info', 'pg_lsn, pg_lsn, boolean'),
      ('pg_walinspect', 'pg_get_wal_records_info', 'pg_lsn, pg_lsn')
    ) as f (source, name, arguments)
    left join pg_extension e on e.extname = f.source
)
select capability from (
  select 'superuser login (the write phases run as the database''s superuser)' as capability,
         (select rolsuper from pg_catalog.pg_roles where rolname = current_user) as held
  union all
  select 'PostgreSQL 18 or later', current_setting('server_version_num')::integer >= 180000
  union all
  select f.name || '(' || f.arguments || ') of ' || f.source,
         f.found or (f.uninstalled and (select before_boot from pending))
    from functions f
  union all
  select capability, held from (values
    ('physical replication slot capacity (max_replication_slots)',
      current_setting('max_replication_slots')::integer > (select count(*) from pg_replication_slots)),
    ('physical replication slot WAL (wal_level replica or logical)', current_setting('wal_level') in ('replica', 'logical')),
    ('writable primary database', not pg_is_in_recovery() and current_setting('default_transaction_read_only') = 'off')
  ) as settings (capability, held)
) as needs (capability, held)
where not held
