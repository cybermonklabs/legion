-- 20261206090014_pull_request_heads_lifetime.census.sql
--
-- The migration adds three nullable columns and a trigger that runs only on later updates of
-- pull_request_heads: it refuses and rewrites no existing row.
select 0;
