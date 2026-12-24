-- The capabilities loadgen continuation-writes needs on its database, one row naming each one the
-- login lacks. continuation-writes refuses the database before its first change where a row comes
-- back, and continuation-run.sh's copy_preflight reads this file beside the copy's own needs before
-- Dispatch boots on a copy. It reads default_transaction_read_only, not transaction_read_only, so
-- copy_preflight can run it in a read-only transaction.
select capability from (values
  ('physical replication slot (superuser or REPLICATION)',
    (select rolsuper or rolreplication from pg_roles where rolname = current_user)),
  ('physical replication slot EXECUTE',
    has_function_privilege('pg_catalog.pg_create_physical_replication_slot(name,boolean,boolean)', 'EXECUTE')),
  ('physical replication slot capacity (max_replication_slots)',
    current_setting('max_replication_slots')::integer > (select count(*) from pg_replication_slots)),
  ('physical replication slot WAL (wal_level replica or logical)', current_setting('wal_level') in ('replica', 'logical')),
  ('writable primary database', not pg_is_in_recovery() and current_setting('default_transaction_read_only') = 'off'),
  ('CHECKPOINT (superuser or pg_checkpoint)', pg_has_role(current_user, 'pg_checkpoint', 'USAGE')),
  ('ownership of public.issues',
    pg_has_role(current_user, (select relowner from pg_class where oid = 'public.issues'::regclass), 'USAGE')),
  ('ownership of public.issue_list_times',
    pg_has_role(current_user, (select relowner from pg_class where oid = 'public.issue_list_times'::regclass), 'USAGE')),
  ('SELECT on public.issues', has_table_privilege('public.issues', 'SELECT')),
  ('SELECT on public.events', has_table_privilege('public.events', 'SELECT')),
  ('SELECT on public.issue_list_times', has_table_privilege('public.issue_list_times', 'SELECT')),
  ('INSERT on public.issue_list_times', has_table_privilege('public.issue_list_times', 'INSERT')),
  ('UPDATE on public.issue_list_times', has_table_privilege('public.issue_list_times', 'UPDATE')),
  ('pg_read_all_stats', pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')),
  ('pg_current_wal_lsn EXECUTE', has_function_privilege('pg_catalog.pg_current_wal_lsn()', 'EXECUTE')),
  ('pg_stat_force_next_flush EXECUTE', has_function_privilege('pg_catalog.pg_stat_force_next_flush()', 'EXECUTE')),
  ('pg_stat_clear_snapshot EXECUTE', has_function_privilege('pg_catalog.pg_stat_clear_snapshot()', 'EXECUTE'))
) as needs (capability, held)
where not held
