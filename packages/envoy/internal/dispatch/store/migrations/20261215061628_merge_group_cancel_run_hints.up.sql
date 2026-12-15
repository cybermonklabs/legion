-- 20261215061628_merge_group_cancel_run_hints.up.sql
--
-- The runs of an entry's workflow on merge-queue branches that workflow_run deliveries name, for
-- the merge-group cancel. A pass of a checks_requested event reads each hinted merge_group run of
-- its group's branch and head by its ID, and takes it as the asking run only where GitHub's answer
-- confirms it, in place of listing the workflow's runs until the asking run appears
-- (cancel.RecordRunHint, the pass's hintedAsking). A pass that decides within 30 seconds of the
-- worker's last listing of the unfinished runs reads by its ID each run a delivery named since that
-- listing began, in place of listing again (the pass's unfinishedRuns). A row is never a fact the
-- decision reads: any NATS user granted GitHub's lane can publish a workflow_run envelope.
--
-- merge_group_cancel_run_hints: one row for each run of an entry's workflow that a delivery named.
--   repo, workflow      the DISPATCH_MERGE_GROUP_CANCELS entry: the repository, lowercased, and its
--                       workflow file.
--   head_branch         the run's gh-readonly-queue branch, without refs/heads/, as the delivery
--                       named it.
--   head_sha            the run's head commit, as the delivery named it.
--   run_id              the run's ID, as the delivery named it.
--   event               the run's event as the run's first delivery named it: merge_group, or
--                       workflow_dispatch for a dispatch on a queue branch.
--   run_attempt         the latest attempt a delivery named, 0 where none named one.
--   status              completed once a delivery named that attempt completed, else the first
--                       status a delivery named of it, '' where none named one. A delivery of an
--                       earlier attempt, or of another status of the attempt, changes neither.
--   received_at         when Dispatch first recorded the run.
--   delivered_at        when a delivery last named the run, whatever attempt and status it named.
-- The primary key leads with the columns a pass reads the hints of one branch and head by. A pass
-- reads only the hints of the last 72 hours (cancel.Retention), and the purge deletes the rows no
-- delivery named in that time.
--
-- merge_group_cancel_events gains two columns:
--   hint_wakes          how many runs' first hints found the event open and still looking for its
--                       asking run (cancel.RecordRunHint). A pass reads it beside the hints, and a
--                       pass that leaves the event waiting for its asking run makes it due at once
--                       where it moved since, so a hint recorded while the pass holds the event is
--                       never lost.
--   refused_hint_runs   the hinted runs GitHub's read refused as the event's asking run, which no
--                       later pass of the event reads again. A repeated delivery that opens the
--                       event again empties it.
--
-- The release before this one neither reads nor writes the new table or the new columns, so it
-- rolls beside this one: the two columns have constant defaults, which Postgres adds without
-- rewriting the events table. While a process of that release takes a workflow_run envelope, no
-- hint is recorded, and the pass lists the asking run as it did.
create table merge_group_cancel_run_hints (
    repo text not null,
    workflow text not null,
    head_branch text not null,
    head_sha text not null,
    run_id bigint not null,
    event text not null,
    -- GitHub's run_attempt is an API integer counter, distinct from the int64 run ID.
    -- https://docs.github.com/en/rest/actions/workflow-runs#get-a-workflow-run-attempt
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    status text not null,
    received_at timestamptz not null,
    delivered_at timestamptz not null,
    primary key (repo, workflow, head_branch, head_sha, run_id)
);

alter table merge_group_cancel_events
    add column hint_wakes bigint not null default 0,
    add column refused_hint_runs bigint[] not null default '{}';
