-- pgmigrate:non-transactional
-- 20270102045602_ci_check_runs_head_suite_created.up.sql
--
-- The index of a commit's check runs with the time of their suite. After a gap of the CI lane the merge window
-- asks for all open commits of a repository whether GitHub made a fact of the commit before the end of the gap
-- (ci_heads_unproved). With the time in the index, that read opens only the rows that lack it.
--
-- It takes the place of ci_check_runs_head, with whose two columns it begins. The store drops that index once
-- this one is valid (store.RetiredIndexes). A migration cannot do it: on a large table this build is owed to the
-- background job, and it does not stand yet when the next migration runs.
create index concurrently if not exists ci_check_runs_head_suite_created
    on ci_check_runs (lower(repo), head_sha, check_suite_created_at);
