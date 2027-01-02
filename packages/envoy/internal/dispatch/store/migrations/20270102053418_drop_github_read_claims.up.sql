-- 20270102053418_drop_github_read_claims.up.sql
--
-- duty_holds says now which reading of a file at GitHub runs.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
-- legion-envoy-v91.0.0 stopped using github_read_claims.
-- squawk-ignore ban-drop-table
drop table public.github_read_claims;
