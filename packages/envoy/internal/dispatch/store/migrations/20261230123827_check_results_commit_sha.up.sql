-- pgmigrate:non-transactional
-- Find newer results at one commit for delivery.AnsweredCommitPulls. Build outside a
-- transaction so writes of check_results go on during the build.
create index concurrently if not exists check_results_commit_sha on check_results (commit_sha, created_at);
