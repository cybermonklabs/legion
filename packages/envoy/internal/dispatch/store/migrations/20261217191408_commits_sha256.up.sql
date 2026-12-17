-- 20261217191408_commits_sha256.up.sql
--
-- The columns that store a commit admit a SHA-256 repository's commit, 64 lowercase hex digits,
-- beside a SHA-1 repository's 40 (commitid.Pattern): the commit a check's result ran at
-- (check_results), a spec check's result (spec_check_results), a deploy's build (deploys) and the
-- head of a read of a CI-results run (spec_check_run_reads). GitHub, git and a CI job name a
-- SHA-256 repository's commits in 64 digits, so a 40-digit check refuses every result, deploy and
-- run read of such a repository. check_states and check_state_sets were widened the same way by
-- 20261217175329_check_states_sha256_heads.
--
-- A widening: every row the old checks admit, the new ones admit, so the release before this one,
-- which writes only 40-digit commits through these routes, rolls beside this one. Each subcommand
-- is catalog-only: the drop without cascade, and the check added not valid, which scans no stored
-- row and still refuses every row written after it. ACCESS EXCLUSIVE on each table lasts for its
-- catalog write alone, under the runner's lock_timeout and statement_timeout. No validation is
-- needed later, since each replaced check is narrower.
alter table check_results
    -- squawk-ignore ban-drop-constraint
    drop constraint check_results_commit_sha_check,
    add constraint check_results_commit_sha_check
        check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;

alter table spec_check_results
    -- squawk-ignore ban-drop-constraint
    drop constraint spec_check_results_commit_sha_check,
    add constraint spec_check_results_commit_sha_check
        check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;

alter table deploys
    -- squawk-ignore ban-drop-constraint
    drop constraint deploys_commit_sha_check,
    add constraint deploys_commit_sha_check
        check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;

alter table spec_check_run_reads
    -- squawk-ignore ban-drop-constraint
    drop constraint spec_check_run_reads_head_sha_check,
    add constraint spec_check_run_reads_head_sha_check
        check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
