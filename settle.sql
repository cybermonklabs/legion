set vacuum_cost_delay = 0;
vacuum (analyze, parallel 8);
checkpoint;
select 'SETTLED', current_database(), clock_timestamp()::timestamptz(0);
