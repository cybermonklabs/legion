-- 20261206090025_check_states_backfill.census.sql
--
-- The backfill reads pull_request_heads and issue_external_links and writes only
-- check_states_owed, which holds no row at deploy: its marks are new work owed, not a rewrite.
select 0;
