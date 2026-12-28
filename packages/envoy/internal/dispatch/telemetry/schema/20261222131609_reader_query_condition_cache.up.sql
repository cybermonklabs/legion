-- The readers' roles read with ClickHouse's query condition cache off (use_query_condition_cache =
-- 0). On 26.8.34.13, the ClickHouse Legion's IaC runs, the cache can keep a block as matching no
-- row of an outer WHERE above a subquery's PREWHERE and LIMIT; after an INSERT makes a row of that
-- block match, the same query still skips it (fixed by ClickHouse#121946 in 26.12.3.7, not in
-- 26.8). A readonly user cannot set it per query, so the roles carry it, as they carry
-- query_plan_join_swap_table. ADD SETTINGS keeps the roles' limits and may run again; the schema
-- login holds ALTER ROLE on these two roles alone.
ALTER ROLE legion_reader, legion_dispatch_reader ON CLUSTER events ADD SETTINGS use_query_condition_cache = 0;

SELECT throwIf(1, 'planted: an old migration fails');
