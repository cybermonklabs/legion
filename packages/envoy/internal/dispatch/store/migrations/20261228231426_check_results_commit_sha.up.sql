-- pgmigrate:non-transactional
-- INFRA-3663: the results at one commit, newest last, for delivery.AnsweredCommitPulls and
-- delivery.RereadOldestCommitPullAnswers. Built CONCURRENTLY outside a transaction, so writes of
-- check_results go on during the build.
create index concurrently if not exists check_results_commit_sha on check_results (commit_sha, created_at);
