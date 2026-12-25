-- Record the CI-results catch-up requests, and the runs each request found that no read is
-- recorded of. A request names a repository and a range, [since, until), and covers each run of
-- the two CI-results workflows that changed in it: created before until, and created or updated
-- (GitHub's updated_at, which a re-run moves) at or after since. An operator inserts one by hand,
-- reason null, and deletes the row to cancel it, its gaps with it. Dispatch inserts one for each
-- repository a project defaults to when it detects that events may be lost (the reason names the
-- detection: stream_recreated, durable_behind, durable_created_at_tip, messages_lost), one for an
-- envelope's repository when it drops a CI-results envelope it owes (owed_unsaved, owed_expired),
-- and one for a run's repository when the event store holds the run completed and no read of it is
-- recorded (run_missing); a request Dispatch inserted whose listing has not started is folded into
-- the next one for its repository. Dispatch cuts a range longer than 72 days into rows of 72 days,
-- each requested at its own until, so the oldest is taken first.
--
-- The delivery reconcile's pass takes a request not finished (enumerated_at null or open above 0):
-- one holding an open gap whose run started six to seven days ago first, since its reports expire
-- seven days after their upload, then one not yet listed whose range reaches into those days, then
-- the oldest. It lists the runs of the two workflows created from 65 days before since (a re-run
-- starts up to 30 days after its run's creation and runs up to 35) but never more than 72 days
-- before until, to until, oldest window first: each whole window's runs that no read of the
-- latest attempt is recorded of become rows of ci_results_catchup_gaps, with the time the run's
-- latest attempt started (run_started_at), and listing_path and listed_through note the workflow
-- and the end of its last whole window, so a listing a pass's bounds cut short goes on from there.
-- Once both are listed it sets enumerated_at, gaps and open, and reads a few gaps not yet closed
-- each pass, those started six to seven days ago first, then the least recently tried (tried_at).
-- A read that records or refuses the run, or that GitHub answers 404, closes its gap, as does a
-- run GitHub left queued with no job for more than a day (abandoned); a gap whose read made no
-- progress in consecutive tries (failures) closes as failed. A request whose listing failed in
-- consecutive passes (listing_failures), whose repository the App is not installed on, or that
-- names a repository no project defaults to or no repository at all, ends with the reason in
-- ended. A range is at most 72 days, the longest a run can hold a report to record after its
-- creation, and ends no later than the request (requested_at), since the pass lists each window
-- once: a run that changed after its window was listed would be missed.
--
-- ci_results_missing_runs holds each attempt of a CI-results run the delivery reconcile counted
-- lost (detected_at), once, with the reason: missing, an attempt the event store holds completed
-- (or with every job completed) an hour ago or more that no read is recorded of, for which it
-- requests one catch-up; or artifact_expired, an attempt whose recorded read refused it as
-- ARTIFACT_EXPIRED. A row is deleted seven days on, once the attempt is past the check's reach.
--
-- ci_results_read_answers holds the answers of GitHub that the delivery reconcile's read of one
-- attempt of a CI-results run got and that never change (answer names it: the spec directory's
-- listing at the run's commit, a spec file by its blob, a push run's caller file, the attempt's
-- jobs, a reporting job's artifact or report, a check run, the jobs of a workflow file at a
-- commit), so a read that a pass's bounds or a restart cut short goes on from them and a read
-- that keeps no new one counts as stuck. size is the answer's bytes; body holds them, or null past
-- 8 MiB for one answer or 32 MiB for the attempt. A read that finishes deletes its attempt's rows,
-- and each pass deletes the rows kept seven days ago or earlier.
--
-- New tables alone: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes them.
create table ci_results_catchups (
  repo text not null,
  since timestamptz not null,
  until timestamptz not null,
  requested_at timestamptz not null default now(),
  enumerated_at timestamptz,
  -- A count of runs of one repository in one range of at most 72 days.
  -- squawk-ignore prefer-bigint-over-int
  gaps integer,
  -- A count of runs of one repository in one range of at most 72 days.
  -- squawk-ignore prefer-bigint-over-int
  open integer,
  -- A count of consecutive passes, which delivery.CIResultsCatchUpTries bounds.
  -- squawk-ignore prefer-bigint-over-int
  listing_failures integer not null default 0,
  ended text,
  reason text,
  listing_path text,
  listed_through timestamptz,
  primary key (repo, requested_at),
  constraint ci_results_catchups_range check (since < until and until - since <= interval '72 days' and until <= requested_at)
);

create table ci_results_catchup_gaps (
  repo text not null,
  requested_at timestamptz not null,
  run_id bigint not null,
  attempt bigint not null,
  run_started_at timestamptz,
  tried_at timestamptz,
  -- A count of consecutive passes, which delivery.CIResultsCatchUpTries bounds.
  -- squawk-ignore prefer-bigint-over-int
  failures integer not null default 0,
  closed_at timestamptz,
  outcome text,
  primary key (repo, requested_at, run_id),
  foreign key (repo, requested_at) references ci_results_catchups (repo, requested_at) on delete cascade
);

create table ci_results_missing_runs (
  repo text not null,
  run_id bigint not null,
  attempt bigint not null,
  reason text not null,
  detected_at timestamptz not null default now(),
  primary key (repo, run_id, attempt),
  constraint ci_results_missing_runs_reason check (reason in ('missing', 'artifact_expired'))
);

create table ci_results_read_answers (
  repo text not null,
  run_id bigint not null,
  attempt bigint not null,
  answer text not null,
  size bigint not null,
  body bytea,
  kept_at timestamptz not null default now(),
  primary key (repo, run_id, attempt, answer)
);
