select pg_stat_reset();
select pg_catalog.pg_stat_reset_single_table_counters('graph_tuples'::regclass);
select pg_catalog.pg_stat_reset_shared('bgwriter');
select pg_catalog.U&"pg\005Fstat_reset"();
