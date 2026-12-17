-- 20261217191410_deploys_commit_sha256.up.sql
--
-- deploys.commit_sha, the commit a deploy built, admits a SHA-256 repository's commit, 64
-- lowercase hex digits, beside a SHA-1 repository's 40 (commitid.Pattern), as 20261217191408
-- widens check_results.commit_sha, and for the same reason.
--
-- A widening the release before this one rolls beside; one statement, the add not valid, so it
-- scans no stored row. One table to a migration, as 20261217191408 says why: the deploy fan-out
-- holds deploys and then reads check_results in one transaction, the order opposite to a migration
-- that would take both.
alter table deploys
    -- squawk-ignore ban-drop-constraint
    drop constraint deploys_commit_sha_check,
    add constraint deploys_commit_sha_check
        check (commit_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
