-- 20261215061628_merge_group_cancel_run_hints.up.sql
--
-- The merge_group runs that workflow_run deliveries name, for the merge-group cancel. A pass of a
-- checks_requested event reads each hinted run of its group's branch and head by its ID, and takes
-- it as the asking run only where GitHub's answer confirms it, in place of listing the workflow's
-- runs until the asking run appears (cancel.RecordRunHint, the pass's hintedAsking). A row is never
-- a fact the decision reads: any NATS user granted GitHub's lane can publish a workflow_run envelope.
--
-- merge_group_cancel_run_hints: one row for each run of an entry's workflow that a delivery named.
--   repo, workflow      the DISPATCH_MERGE_GROUP_CANCELS entry: the repository, lowercased, and its
--                       workflow file.
--   head_branch         the run's gh-readonly-queue branch, without refs/heads/, as the delivery
--                       named it.
--   head_sha            the run's head commit, as the delivery named it.
--   run_id              the run's ID, as the delivery named it.
--   received_at         when Dispatch first recorded the hint. Each action of the run and each
--                       redelivery names the same run again, and adds and changes no row.
-- The primary key leads with the columns a pass reads the hints of one branch and head by. A pass
-- reads only the hints of the last 72 hours (cancel.Retention), and the purge deletes the older ones.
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
    received_at timestamptz not null,
    primary key (repo, workflow, head_branch, head_sha, run_id)
);

alter table merge_group_cancel_events
    add column hint_wakes bigint not null default 0,
    add column refused_hint_runs bigint[] not null default '{}';
