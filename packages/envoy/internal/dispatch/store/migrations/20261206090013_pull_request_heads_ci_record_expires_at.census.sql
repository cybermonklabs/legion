-- 20261206090013_pull_request_heads_ci_record_expires_at.census.sql
--
-- The migration adds two nullable columns, a partial index, and a trigger that runs only on later
-- updates of pull_request_heads: it refuses and rewrites no existing row.
select 0;
