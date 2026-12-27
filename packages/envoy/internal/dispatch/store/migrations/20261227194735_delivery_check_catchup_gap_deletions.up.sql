-- 20261227194735_delivery_check_catchup_gap_deletions.up.sql
--
-- A gap of a PR-checks catch-up (delivery_check_catchup_gaps) can end proved deleted, and records
-- the two reads that decide a run GitHub answers with 404.
--
-- outcome 'deleted': in one pass, the read of the gap's run by its id answered 404
-- (run_read_status), and the read of the same repository, GET /repos/{owner}/{repo}, answered
-- 200 naming that repository (repository_read_status). Both are recorded on the gap; a listing
-- that omits the run proves nothing. A deleted gap names no reason and no failed attempt. The
-- request counts deleted gaps apart from closed and unavailable ones
-- (delivery_check_catchups.deleted, 20261227194734), and the merge gate passes over them.
--
-- Where the run's read answers 404 and the repository's read in the same pass fails (any status
-- but 200, an answer naming another repository, or no answer), the gap is unavailable with reason
-- run_not_found, and run_read_status, repository_read_status (null with no answer) and
-- repository_read_error record the two reads. A run read answering 410 is unavailable with reason
-- run_not_found and run_read_status 410, with no repository read.
--
-- Reason jobs_over_pass_budget: the numbered jobs listing of the attempt the run's read named
-- counts more jobs than one pass's request budget can list, at the page size GitHub answers, so no
-- pass can read it whole. It names the failed attempt, as jobs_not_found does.
--
-- One table to a migration, as 20261221052955 says why. Catalog changes alone: nullable columns
-- with no default, and the check replaced in one statement, added not valid. The new check admits
-- every row the old one admits, so no stored row is scanned and none needs validating. The release
-- before never names delivery_check_catchup_gaps.
alter table delivery_check_catchup_gaps
    -- run_read_status and repository_read_status hold HTTP statuses, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    add column run_read_status integer,
    -- squawk-ignore prefer-bigint-over-int
    add column repository_read_status integer,
    add column repository_read_error text,
    -- squawk-ignore ban-drop-constraint
    drop constraint delivery_check_catchup_gaps_outcome,
    add constraint delivery_check_catchup_gaps_outcome check ((
        (outcome is null and reason is null and failed_attempt is null)
        or (outcome = 'closed' and reason is null and failed_attempt is null)
        or (outcome = 'deleted' and reason is null and failed_attempt is null
            and run_read_status = 404 and repository_read_status = 200)
        or (outcome = 'unavailable' and (reason = 'run_not_found'
            or (reason in ('jobs_not_found', 'jobs_empty_unproved', 'jobs_over_pass_budget') and failed_attempt is not null)))
    ) is true) not valid;
