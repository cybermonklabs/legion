-- 20261228160602_delivery_check_catchup_gap_deletions.up.sql
--
-- A gap of a PR-checks catch-up (delivery_check_catchup_gaps) can end proved deleted, records the
-- two reads that decide a run GitHub answers with 404, and holds the progress of a numbered jobs
-- listing that one pass's request budget cannot finish.
--
-- outcome 'deleted': in one pass, the read of the gap's run by its id answered 404
-- (run_read_status), and the read of the same repository, GET /repos/{owner}/{repo}, answered
-- 200 naming that repository (repository_read_status). Both are recorded on the gap; a listing
-- that omits the run proves nothing. A deleted gap names no reason and no failed attempt. The
-- request counts deleted gaps apart from closed and unavailable ones
-- (delivery_check_catchups.deleted, 20261228160601), and the merge gate passes over them.
--
-- Where the run's read answers 404 and the repository's read in the same pass fails (any status
-- but 200, an answer naming another repository, or no answer), the gap is unavailable with reason
-- run_not_found, and run_read_status, repository_read_status (null with no answer) and
-- repository_read_error record the two reads. A run read answering 410 is unavailable with reason
-- run_not_found and run_read_status 410, with no repository read.
--
-- The numbered jobs listing of a gap's completed attempt is owed work that passes share: each page
-- read is recorded at once, so the next pass reads on from the page after it and reads no page
-- twice. jobs_attempt is the attempt the listing is of, jobs_next_page the page the next read asks
-- for (null while no listing is partway), jobs_total the total_count every page so far named,
-- jobs_restarted whether the listing of jobs_attempt started again from page 1 once, and
-- jobs_listed the jobs of the pages read, as GitHub sent them. A page that names another
-- total_count, a page holding a job of another run or attempt, or pages that end without holding
-- exactly the jobs counted, start the listing again from page 1 once; the second time the gap is
-- unavailable with reason jobs_listing_changed and the failed attempt. A gap with a listing partway
-- counts in_progress (delivery_check_catchups.in_progress, 20261228160601). A gap that closes or
-- becomes unavailable clears the listing. A pass that ends the listing without settling the gap
-- clears jobs_next_page, jobs_total and jobs_listed and keeps jobs_attempt and jobs_restarted, so
-- the listing of that attempt starts again only once.
--
-- One table to a migration, as 20261221052955 says why. Catalog changes alone: nullable columns
-- with no default, and the check replaced in one statement, added not valid. The new check admits
-- every row the old one admits, so no stored row is scanned and none needs validating. The release
-- before never names delivery_check_catchup_gaps.
alter table delivery_check_catchup_gaps
    -- run_read_status, repository_read_status, jobs_attempt, jobs_next_page and jobs_total hold HTTP
    -- statuses, a run attempt, a page number and a count of one attempt's jobs, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    add column run_read_status integer,
    -- squawk-ignore prefer-bigint-over-int
    add column repository_read_status integer,
    add column repository_read_error text,
    -- squawk-ignore prefer-bigint-over-int
    add column jobs_attempt integer,
    -- squawk-ignore prefer-bigint-over-int
    add column jobs_next_page integer,
    -- squawk-ignore prefer-bigint-over-int
    add column jobs_total integer,
    add column jobs_restarted boolean,
    add column jobs_listed jsonb,
    -- squawk-ignore ban-drop-constraint
    drop constraint delivery_check_catchup_gaps_outcome,
    add constraint delivery_check_catchup_gaps_outcome check ((
        (outcome is null and reason is null and failed_attempt is null)
        or (outcome = 'closed' and reason is null and failed_attempt is null)
        or (outcome = 'deleted' and reason is null and failed_attempt is null
            and run_read_status = 404 and repository_read_status = 200)
        or (outcome = 'unavailable' and (reason = 'run_not_found'
            or (reason in ('jobs_not_found', 'jobs_empty_unproved', 'jobs_listing_changed') and failed_attempt is not null)))
    ) is true) not valid;

-- The read role dispatch_reader reads each column this migration adds. None holds a key, a token
-- or a hash: repository_read_error is the text of a failed read, and jobs_listed the IDs of the
-- jobs a numbered listing has listed so far.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (jobs_attempt, jobs_listed, jobs_next_page, jobs_restarted, jobs_total,
    repository_read_error, repository_read_status, run_read_status)
    on public.delivery_check_catchup_gaps to dispatch_reader;
end
$$;
