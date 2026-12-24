-- The capabilities loadgen continuation-writes needs on its database, one row naming each one the
-- login lacks. continuation-writes refuses the database before its first change where a row comes
-- back, and continuation-run.sh's copy_preflight reads this file beside the copy's own needs before
-- Dispatch boots on a copy. It reads default_transaction_read_only, not transaction_read_only, so
-- copy_preflight can run it in a read-only transaction. Before that boot the head's migrations have
-- not run, so copy_preflight sets continuation.preflight to before-boot: a missing table then counts
-- as held where the login may create in public, since a migration creates it, and a missing
-- pg_walinspect, with its functions, where the login is a superuser, since the write phases' setup
-- creates it and it is no trusted extension; after the boot each must exist, and continuation-writes
-- sets continuation.preflight to after-boot on its own session, so a value a role, database or URL
-- option gives credits nothing there.
-- functions holds each function the write phases' statements call, those behind the system views
-- they read and the operators they apply included, by the name and argument types (oidvectortypes)
-- PostgreSQL resolves the call to: pg_catalog's, or pg_walinspect's in the schema that holds it. An
-- installed pg_walinspect must hold each of its own, whatever its version. They are found in
-- pg_proc, not by to_regprocedure, which raises an error rather than answering where the login
-- lacks USAGE on the schema, a need of its own below.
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
), functions as (
  select f.source, f.name, f.arguments, f.source = 'pg_walinspect' and w.extnamespace is null as uninstalled,
         (select p.oid from pg_proc p
           where p.pronamespace = case f.source when 'pg_catalog' then 'pg_catalog'::regnamespace else w.extnamespace end
             and p.proname = f.name and oidvectortypes(p.proargtypes) = f.arguments) as proc
    from (values
      ('pg_catalog', 'chareq', '"char", "char"'),
      ('pg_catalog', 'clock_timestamp', ''),
      ('pg_catalog', 'count', ''),
      ('pg_catalog', 'current_database', ''),
      ('pg_catalog', 'current_setting', 'text'),
      ('pg_catalog', 'extract', 'text, timestamp with time zone'),
      ('pg_catalog', 'format_type', 'oid, integer'),
      ('pg_catalog', 'int24gt', 'smallint, integer'),
      ('pg_catalog', 'int4gt', 'integer, integer'),
      ('pg_catalog', 'int8', 'integer'),
      ('pg_catalog', 'int8', 'numeric'),
      ('pg_catalog', 'int8mi', 'bigint, bigint'),
      ('pg_catalog', 'int8pl', 'bigint, bigint'),
      ('pg_catalog', 'json_agg', 'anyelement'),
      ('pg_catalog', 'json_build_object', '"any"'),
      ('pg_catalog', 'json_object_agg', '"any", "any"'),
      ('pg_catalog', 'max', 'integer'),
      ('pg_catalog', 'max', 'timestamp with time zone'),
      ('pg_catalog', 'name', 'text'),
      ('pg_catalog', 'nameeq', 'name, name'),
      ('pg_catalog', 'namene', 'name, name'),
      ('pg_catalog', 'nameregexne', 'name, text'),
      ('pg_catalog', 'oideq', 'oid, oid'),
      ('pg_catalog', 'pg_create_physical_replication_slot', 'name, boolean, boolean'),
      ('pg_catalog', 'pg_current_wal_lsn', ''),
      ('pg_catalog', 'pg_filenode_relation', 'oid, oid'),
      ('pg_catalog', 'pg_get_indexdef', 'oid'),
      ('pg_catalog', 'pg_get_replication_slots', ''),
      ('pg_catalog', 'pg_get_triggerdef', 'oid'),
      ('pg_catalog', 'pg_stat_clear_snapshot', ''),
      ('pg_catalog', 'pg_stat_force_next_flush', ''),
      ('pg_catalog', 'pg_stat_get_analyze_count', 'oid'),
      ('pg_catalog', 'pg_stat_get_autoanalyze_count', 'oid'),
      ('pg_catalog', 'pg_stat_get_autovacuum_count', 'oid'),
      ('pg_catalog', 'pg_stat_get_checkpointer_buffers_written', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_num_performed', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_num_requested', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_num_timed', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_restartpoints_performed', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_restartpoints_requested', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_restartpoints_timed', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_slru_written', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_stat_reset_time', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_sync_time', ''),
      ('pg_catalog', 'pg_stat_get_checkpointer_write_time', ''),
      ('pg_catalog', 'pg_stat_get_db_active_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_blk_read_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_blk_write_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_blocks_fetched', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_blocks_hit', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_checksum_failures', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_checksum_last_failure', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_conflict_all', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_deadlocks', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_idle_in_transaction_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_numbackends', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_parallel_workers_launched', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_parallel_workers_to_launch', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_session_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_sessions', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_sessions_abandoned', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_sessions_fatal', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_sessions_killed', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_stat_reset_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_temp_bytes', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_temp_files', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_tuples_deleted', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_tuples_fetched', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_tuples_inserted', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_tuples_returned', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_tuples_updated', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_xact_commit', 'oid'),
      ('pg_catalog', 'pg_stat_get_db_xact_rollback', 'oid'),
      ('pg_catalog', 'pg_stat_get_dead_tuples', 'oid'),
      ('pg_catalog', 'pg_stat_get_ins_since_vacuum', 'oid'),
      ('pg_catalog', 'pg_stat_get_last_analyze_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_last_autoanalyze_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_last_autovacuum_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_last_vacuum_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_lastscan', 'oid'),
      ('pg_catalog', 'pg_stat_get_live_tuples', 'oid'),
      ('pg_catalog', 'pg_stat_get_mod_since_analyze', 'oid'),
      ('pg_catalog', 'pg_stat_get_numscans', 'oid'),
      ('pg_catalog', 'pg_stat_get_total_analyze_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_total_autoanalyze_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_total_autovacuum_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_total_vacuum_time', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_deleted', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_fetched', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_hot_updated', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_inserted', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_newpage_updated', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_returned', 'oid'),
      ('pg_catalog', 'pg_stat_get_tuples_updated', 'oid'),
      ('pg_catalog', 'pg_stat_get_vacuum_count', 'oid'),
      ('pg_catalog', 'pg_stat_get_wal', ''),
      ('pg_catalog', 'row_to_json', 'record'),
      ('pg_catalog', 'sum', 'bigint'),
      ('pg_catalog', 'sum', 'integer'),
      ('pg_catalog', 'texteq', 'text, text'),
      ('pg_catalog', 'textne', 'text, text'),
      ('pg_catalog', 'timestamptz_eq', 'timestamp with time zone, timestamp with time zone'),
      ('pg_catalog', 'to_json', 'anyelement'),
      ('pg_catalog', 'to_jsonb', 'anyelement'),
      ('pg_catalog', 'to_regclass', 'text'),
      ('pg_walinspect', 'pg_get_wal_block_info', 'pg_lsn, pg_lsn, boolean'),
      ('pg_walinspect', 'pg_get_wal_records_info', 'pg_lsn, pg_lsn')
    ) as f (source, name, arguments)
    left join pg_extension w on w.extname = 'pg_walinspect' and f.source = 'pg_walinspect'
)
select capability from (
  select capability, held from table_needs
  union all
  select 'EXECUTE on ' || f.name || '(' || f.arguments || ') of ' || f.source,
         case when f.proc is not null then has_function_privilege(f.proc, 'EXECUTE')
              when f.uninstalled then (select walinspect_held from creatable)
              else false end
    from functions f
  union all
  select capability, held from (values
    ('physical replication slot (superuser or REPLICATION)',
      (select rolsuper or rolreplication from pg_roles where rolname = current_user)),
    ('physical replication slot capacity (max_replication_slots)',
      current_setting('max_replication_slots')::integer > (select count(*) from pg_replication_slots)),
    ('physical replication slot WAL (wal_level replica or logical)', current_setting('wal_level') in ('replica', 'logical')),
    ('writable primary database', not pg_is_in_recovery() and current_setting('default_transaction_read_only') = 'off'),
    ('CHECKPOINT (superuser or pg_checkpoint)', pg_has_role(current_user, 'pg_checkpoint', 'USAGE')),
    ('pg_read_all_stats', pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')),
    ('USAGE on the pg_walinspect schema',
      coalesce((select has_schema_privilege(e.extnamespace, 'USAGE') from pg_extension e where e.extname = 'pg_walinspect'),
               (select walinspect_held from creatable)))
  ) as server_needs (capability, held)
) as needs (capability, held)
where not held
