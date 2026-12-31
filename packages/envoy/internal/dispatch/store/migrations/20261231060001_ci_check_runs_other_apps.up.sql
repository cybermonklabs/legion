-- pgmigrate:non-transactional
-- 20261231060001_ci_check_runs_other_apps.up.sql
--
-- The index that tells whether an App other than GitHub Actions has reported a check run in a repository, from any
-- commit. The CI repair asks this after a gap of the lane, once a pass for each such App whose suite GitHub calls
-- queued (cievents.askReported). Its predicate is the one that the read repeats.
--
-- The key holds the repository's id before its name: the runs of a renamed repository keep the old name, and a run
-- that only the repair read has the id 0 and is found by its name.
create index concurrently if not exists ci_check_runs_other_apps
    on ci_check_runs (app_id, repository_id, lower(repo)) where app_id <> 15368;
