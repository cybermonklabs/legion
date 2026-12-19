-- SAVEPOINT, EXCEPTION, RESET track_counts and DROP graph_transactions are data here.
select 'pg_stat_reset(); SET track_counts = off; SAVEPOINT attempt; DROP TABLE graph_transactions';
set local application_name = 'track_counts';
select pg_catalog.current_setting('track_counts');
do $$ begin raise notice 'EXCEPTION WHEN others; pg_stat_reset()'; perform 'track_counts'; end $$;
create function accounting_words() returns text language sql as $$ select 'ALTER TABLE graph_node_heads; EXCEPTION' $$;
