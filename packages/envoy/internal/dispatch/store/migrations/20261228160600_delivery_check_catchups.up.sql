-- Record an operator's request for a catch-up of the deploy repository's PR-checks workflow runs
-- (delivery.Reconcile, the check catch-up), and the runs its enumeration found owed. An operator
-- records reread_from_run_id before rollout: the oldest gap closed with the old proof, or the
-- release's first run if no gap was closed. After the Listener and Dispatch drains, the operator
-- inserts a new request with reread_proved and the same bound. No pass reads a gap without a
-- request.
--
-- A request belongs to the delivery settings saved when it was made: the insert trigger fills
-- workflow_path and settings_saved_at from delivery_settings where the insert names neither. A pass
-- reads a request, and the settings routes answer it, only while those two equal the settings'
-- pr_checks_workflow_path and updated_at, so any later save of the settings retires it.
--
-- The passes enumerate the newest request of the deploy repository. An ordinary request starts
-- where the five-minute listing starts when the first pass reads it. A reread starts at the
-- creation time of reread_from_run_id, not the poll's position. The first pass records that time
-- in listing_since. Both enumerate to requested_at, in windows of at most 500 listed runs or
-- under two seconds.
-- After each window it lists in full, a pass writes a row of delivery_check_catchup_gaps for each
-- owed run of the window, with the attempt the listing named and the pass's time as found_at, and
-- records how far it listed: listed_through, the end of the last window listed in full, to the
-- second, and listing_pages, the listing pages decoded for the windows recorded, and sets
-- stalled_passes to 0. A later pass lists on from a second after listed_through, so a pass the
-- request budget ends keeps the windows it finished; a pass that records no window and does not
-- finish the enumeration adds 1 to stalled_passes. Once every window is listed, the pass adds the
-- stored runs owed whose workflow_path names the request's workflow (a row stored with no path is
-- owed only where the listing named its run), at the stored attempt, or the later of the two where
-- the listing named the run too, and stamps enumerated_at, gaps, open (gaps), closed and
-- unavailable (0).
--
-- A run is owed no read where the five-minute listing would skip its jobs
-- (delivery.ListRunIDsSkippingJobs), the jobs-unfetchable mark that 20261228160500 binds to one
-- attempt among the reasons, and the stored row is a completed pr_checks row of that attempt, both
-- read in one statement: a mark of attempt 1 hides no completed attempt 2, and a row still stored
-- as a deploy run, or set back to running, is owed a read even where its jobs are proved. A request
-- with reread_proved skips no run on what Dispatch stores: every run of the listing and of the
-- stored rows of the request's workflow is owed a read.
--
-- A gap keeps its row once it is decided: outcome is null while it is open, closed once a pass
-- read the run by its id and then the attempt's numbered jobs listing in full and the write left a
-- completed pr_checks row of the attempt read with a final jobs proof that holds (or the completed
-- attempt's listing proved it empty: one page that lists no job, names a total_count of exactly 0
-- and carries no Link header), and unavailable where GitHub cannot answer it, with reason and
-- failed_attempt, the attempt that failed: run_not_found (the run's read answered 404 or 410; the
-- gap's attempt), jobs_not_found (the numbered jobs listing of the attempt the run's read named
-- answered 404 to the gap's fifth try or a later one) or jobs_empty_unproved (that listing listed no
-- job and proved no empty attempt to the gap's fifth try or a later one). The writer first takes
-- a run-key advisory lock shared with inserts and locks the stored row, if there is one. It keeps
-- the gap open where that row holds a later attempt. No stored proof closes a gap. The open,
-- closed and unavailable columns count the rows by outcome; a request is
-- finished once enumerated_at is set and open is 0, and owes nothing once unavailable is 0 too.
-- A pass reads the open gaps least recently tried first: before its GitHub read of a gap, a pass
-- commits tries + 1 and its own time as last_tried_at, null before any pass did. A final jobs proof
-- holds as the five-minute listing checks it before it skips a jobs read
-- (delivery.ListRunIDsSkippingJobs): delivery_runs.jobs_final_attempt equal to the stored attempt,
-- jobs_final_digest the digest of the job rows stored now, and no job row under other production
-- settings. The catch-up rejects a by-ID read of the wrong run or an older attempt. It rejects
-- any numbered jobs listing that names a job of another run or attempt.
-- Each proof write takes the same locks as the unavailable write and writes nothing where the
-- stored row or GitHub's read names a workflow path other than the request's. It then sets kind to
-- pr_checks on a row an earlier setting stored as a deploy run of the request's path, and changes
-- nothing else of it, before the run's facts are written under the not-older rule; the jobs are
-- written as a numbered listing, and the gap closes only where the row is then a pr_checks row of
-- the attempt read, completed, with that proof.
-- This migration adds no column to delivery_runs, and no write of the catch-up marks a run's jobs
-- unfetchable.
--
-- Each new column while the release before writes beside this release, where a stale value must
-- only refuse. The release before never names the new tables, so it leaves each column as this
-- release wrote it, and no guard of a write or of a jobs skip of delivery_runs or delivery_run_jobs
-- reads any of them:
--   repo, requested_at, reread_proved, reread_from_run_id: the operator's request.
--   workflow_path, settings_saved_at: every pass and every catch-up write compare them with
--     delivery_settings.pr_checks_workflow_path and updated_at, which a save by either release
--     changes, so a stale scope retires the request: it only refuses.
--   listing_since, listed_through, listing_pages, stalled_passes, enumerated_at, gaps, open, closed,
--     unavailable: the catch-up's own progress and counts, facts of its own listing and reads that
--     no later write makes false; they decide which windows a pass lists and what the settings
--     routes answer.
--   delivery_check_catchup_gaps.run_id and attempt: a read the catch-up owes, which only adds a
--     read. A gap closes only on the catch-up's own read and write of the run, in the transaction
--     that closes it, never on a proof another writer stored, so a proof of the release before,
--     whose listing can store a later attempt's jobs under an earlier attempt, closes no gap.
--   outcome, reason, failed_attempt: written once, together, by the catch-up alone, where outcome is
--     null.
--   found_at, tries, last_tried_at: order the reads, count the tries and age the gaps alone.
create table delivery_check_catchups (
    repo text not null,
    requested_at timestamptz not null default now(),
    reread_proved boolean not null default false,
    reread_from_run_id bigint,
    workflow_path text,
    settings_saved_at timestamptz,
    listing_since timestamptz,
    listed_through timestamptz,
    -- listing_pages, stalled_passes, gaps, open, closed and unavailable count the pages, passes and
    -- runs of one workflow's enumeration, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    listing_pages integer not null default 0,
    -- squawk-ignore prefer-bigint-over-int
    stalled_passes integer not null default 0,
    enumerated_at timestamptz,
    -- squawk-ignore prefer-bigint-over-int
    gaps integer,
    -- squawk-ignore prefer-bigint-over-int
    open integer,
    -- squawk-ignore prefer-bigint-over-int
    closed integer,
    -- squawk-ignore prefer-bigint-over-int
    unavailable integer,
    primary key (repo, requested_at),
    constraint delivery_check_catchups_reread_bound check (
        (reread_from_run_id is null and not reread_proved)
        or (reread_from_run_id is not null and reread_from_run_id > 0)
    )
);

create function delivery_check_catchups_scope() returns trigger language plpgsql as $$
declare
  settings_path text;
  settings_saved timestamptz;
begin
  select s.pr_checks_workflow_path, s.updated_at into settings_path, settings_saved
    from delivery_settings s where s.singleton;
  new.workflow_path := coalesce(new.workflow_path, settings_path);
  new.settings_saved_at := coalesce(new.settings_saved_at, settings_saved);
  return new;
end;
$$;

create trigger delivery_check_catchups_scope before insert on delivery_check_catchups
  for each row execute function delivery_check_catchups_scope();

create table delivery_check_catchup_gaps (
    repo text not null,
    requested_at timestamptz not null,
    run_id bigint not null,
    -- attempt and failed_attempt hold run attempts, and tries a count of passes, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    attempt integer,
    found_at timestamptz not null default now(),
    -- squawk-ignore prefer-bigint-over-int
    tries integer not null default 0,
    last_tried_at timestamptz,
    outcome text,
    reason text,
    -- squawk-ignore prefer-bigint-over-int
    failed_attempt integer,
    primary key (repo, requested_at, run_id),
    constraint delivery_check_catchup_gaps_outcome check ((
        (outcome is null and reason is null and failed_attempt is null)
        or (outcome = 'closed' and reason is null and failed_attempt is null)
        or (outcome = 'unavailable' and (reason = 'run_not_found'
            or (reason in ('jobs_not_found', 'jobs_empty_unproved') and failed_attempt is not null)))
    ) is true)
);

create function delivery_check_run_lock_key(repo text, run_id bigint) returns bigint
language sql immutable strict as $$
  select hashtextextended('delivery-check-run:' || repo || ':' || run_id::text, 0);
$$;

create function delivery_check_run_lock_insert() returns trigger language plpgsql as $$
begin
  perform pg_advisory_xact_lock(delivery_check_run_lock_key(new.repo, new.run_id));
  return new;
end;
$$;

-- This takes SHARE ROW EXCLUSIVE on delivery_runs without scanning or rewriting it.
-- The trigger also fences INSERT from older writers during the rollout.
set local lock_timeout = '500ms';
create trigger delivery_check_run_lock_insert before insert on delivery_runs
  for each row execute function delivery_check_run_lock_insert();

-- The read role dispatch_reader reads each column of the two tables. None holds a key, a token or
-- a hash.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (closed, enumerated_at, gaps, listed_through, listing_pages, listing_since, open,
    repo, requested_at, reread_from_run_id, reread_proved, settings_saved_at, stalled_passes,
    unavailable, workflow_path) on public.delivery_check_catchups to dispatch_reader;
  grant select (attempt, failed_attempt, found_at, last_tried_at, outcome, reason, repo,
    requested_at, run_id, tries) on public.delivery_check_catchup_gaps to dispatch_reader;
end
$$;
