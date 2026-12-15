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
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one. While a process of that release takes a
-- workflow_run envelope, no hint is recorded, and the pass lists the asking run as it did.
create table merge_group_cancel_run_hints (
    repo text not null,
    workflow text not null,
    head_branch text not null,
    head_sha text not null,
    run_id bigint not null,
    received_at timestamptz not null,
    primary key (repo, workflow, head_branch, head_sha, run_id)
);
