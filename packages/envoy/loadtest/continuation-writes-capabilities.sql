-- The capabilities loadgen continuation-writes needs on its database, one row naming each one the
-- login lacks. continuation-writes refuses the database before its first change where a row comes
-- back, and continuation-run.sh's copy_preflight reads this file beside the copy's own needs before
-- Dispatch boots on a copy. It reads default_transaction_read_only, not transaction_read_only, so
-- copy_preflight can run it in a read-only transaction. Before that boot the head's migrations have
-- not run, so copy_preflight sets continuation.preflight to before-boot: a missing table then counts
-- as held where the login may create in public, since a migration creates it, and a missing
-- pg_walinspect where the login is a superuser, since the write phases' setup creates it and it is
-- no trusted extension; after the boot each must exist.
with pending as (
  select coalesce(current_setting('continuation.preflight', true), '') = 'before-boot' as before_boot
), creatable as (
  select before_boot and has_schema_privilege('public', 'CREATE') as table_held,
         before_boot and (select rolsuper from pg_roles where rolname = current_user) as walinspect_held
    from pending
), tables as (
  select t.name, c.oid as rel, c.relowner
    from (values ('issues'), ('events'), ('issue_list_times')) as t (name)
    left join pg_class c on c.oid = to_regclass('public.' || t.name)
), table_needs as (
  select 'ownership of public.' || t.name as capability,
         coalesce(pg_has_role(current_user, t.relowner, 'USAGE'), p.table_held) as held
    from tables t cross join creatable p
   where t.name in ('issues', 'issue_list_times')
  union all
  select n.privilege || ' on public.' || t.name,
         case when t.rel is null then p.table_held else has_table_privilege(t.rel, n.privilege) end
    from (values ('issues', 'SELECT'), ('events', 'SELECT'), ('issue_list_times', 'SELECT'),
                 ('issue_list_times', 'INSERT'), ('issue_list_times', 'UPDATE')) as n (name, privilege)
    join tables t using (name)
    cross join creatable p
)
select capability from (
  select capability, held from table_needs
  union all
  select capability, held from (values
    ('physical replication slot (superuser or REPLICATION)',
      (select rolsuper or rolreplication from pg_roles where rolname = current_user)),
    ('physical replication slot EXECUTE',
      has_function_privilege('pg_catalog.pg_create_physical_replication_slot(name,boolean,boolean)', 'EXECUTE')),
    ('physical replication slot capacity (max_replication_slots)',
      current_setting('max_replication_slots')::integer > (select count(*) from pg_replication_slots)),
    ('physical replication slot WAL (wal_level replica or logical)', current_setting('wal_level') in ('replica', 'logical')),
    ('writable primary database', not pg_is_in_recovery() and current_setting('default_transaction_read_only') = 'off'),
    ('CHECKPOINT (superuser or pg_checkpoint)', pg_has_role(current_user, 'pg_checkpoint', 'USAGE')),
    ('pg_read_all_stats', pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')),
    ('pg_current_wal_lsn EXECUTE', has_function_privilege('pg_catalog.pg_current_wal_lsn()', 'EXECUTE')),
    ('pg_stat_force_next_flush EXECUTE', has_function_privilege('pg_catalog.pg_stat_force_next_flush()', 'EXECUTE')),
    ('pg_stat_clear_snapshot EXECUTE', has_function_privilege('pg_catalog.pg_stat_clear_snapshot()', 'EXECUTE')),
    ('USAGE on the pg_walinspect schema',
      coalesce((select has_schema_privilege(e.extnamespace, 'USAGE') from pg_extension e where e.extname = 'pg_walinspect'),
               (select walinspect_held from creatable)))
  ) as server_needs (capability, held)
) as needs (capability, held)
where not held
