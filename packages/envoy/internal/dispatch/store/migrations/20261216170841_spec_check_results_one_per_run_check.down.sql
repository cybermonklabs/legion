-- 20261216170841_spec_check_results_one_per_run_check.down.sql
--
-- Drops the key of one result for each check, run, attempt and check run. An operator runs it by
-- hand; a release that writes with `on conflict` on this key fails every write without it.
drop index if exists spec_check_results_run_check;
