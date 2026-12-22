-- pgmigrate:non-transactional
-- replaces: 20261203134531_spec_check_run_reads_commit.up.sql sha256:32b38a90026cf5f2f39096c06adba6c84282a2a0a2640b9d29f663d8c6c31e50
-- 20261203134531_spec_check_run_reads_commit.up.sql
--
-- The index behind run_reads, the member GET /api/v1/projects/{key}/results answers beside the
-- results of a project at a commit: every read Dispatch recorded of a CI-results run of that
-- project at that commit (specresults.ReadsAt, `where project_key = $1 and head_sha = $2`). The
-- one index spec_check_run_reads held before this, its primary key on (repository, run_id,
-- attempt), serves no read by project and commit, so each read of the route would scan the whole
-- table, which keeps every read of every run. Through this index it reads the few rows of that
-- project and commit, and sorts them newest first.
--
-- It is the one statement of this file because pgmigrate admits exactly one concurrent index
-- build in a non-transactional migration (nontransactional.go's concurrentIndex). It is built
-- `concurrently`, outside the runner's transaction, because a read of a run writes its row while
-- this build runs: a concurrent build takes SHARE UPDATE EXCLUSIVE on spec_check_run_reads and no
-- ACCESS EXCLUSIVE lock, so no read and no write of the table waits for it. It is a performance
-- index: no constraint depends on it. A failed concurrent build leaves an INVALID index of this
-- name on spec_check_run_reads, which the runner drops with DROP INDEX CONCURRENTLY and builds
-- again on the next attempt.
-- An ordinary index refuses and rewrites no row.
-- By hand, `20261203134531_spec_check_run_reads_commit.down.sql` drops the index concurrently and
-- keeps the version row, so no boot builds it again; its `.up.sql` statement run by hand does.
-- replaces: 20261203134531_spec_check_run_reads_commit.up.sql sha256:e5701fc0095f9665edb600bfd6726e5899cb1640d78191db7e419f8a2256fc47

create index concurrently if not exists spec_check_run_reads_project_commit
    on spec_check_run_reads (project_key, head_sha);
