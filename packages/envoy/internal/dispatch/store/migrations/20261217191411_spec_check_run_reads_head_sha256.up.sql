-- 20261217191411_spec_check_run_reads_head_sha256.up.sql
--
-- spec_check_run_reads.head_sha, the head of a read of a CI-results run, admits a SHA-256
-- repository's commit, 64 lowercase hex digits, beside a SHA-1 repository's 40
-- (commitid.Pattern), as 20261217191408 widens check_results.commit_sha, and for the same reason.
--
-- A widening the release before this one rolls beside; one statement, the add not valid, so it
-- scans no stored row. One table to a migration, as 20261217191408 says why.
alter table spec_check_run_reads
    -- squawk-ignore ban-drop-constraint
    drop constraint spec_check_run_reads_head_sha_check,
    add constraint spec_check_run_reads_head_sha_check
        check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
