-- 20261217191408_check_results_commit_sha256.up.sql
--
-- check_results.commit_sha, the commit a check's result ran at, admits a SHA-256 repository's
-- commit, 64 lowercase hex digits, beside a SHA-1 repository's 40 (commitid.Pattern): GitHub, git
-- and a CI job name a SHA-256 repository's commits in 64 digits, so a 40-digit check refuses every
-- result recorded in such a repository.
--
-- A widening: every row the old check admits, the new one admits, so the release before this one,
-- which writes only 40-digit commits, rolls beside this one. The drop and the add are one
-- statement, and the add is not valid, so it scans no stored row and still refuses every row
-- written after it.
--
-- One table to a migration: the runner applies each migration in a transaction of its own, which
-- holds the ACCESS EXCLUSIVE lock it takes until it commits. Two tables in one transaction would
-- hold the first table's lock through the wait for the second's, and a writer that takes the two in
-- the other order would deadlock against it. Its siblings 20261217191409 to 20261217191411 widen
-- the other three commit columns the same way, each alone.
alter table check_results
    -- squawk-ignore ban-drop-constraint
    drop constraint check_results_commit_sha_check,
    add constraint check_results_commit_sha_check
        check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
