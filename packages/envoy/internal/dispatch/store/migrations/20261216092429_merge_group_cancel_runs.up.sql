-- 20261216092429_merge_group_cancel_runs.up.sql
-- replaces: 20261216092429_merge_group_cancel_runs.up.sql sha256:13c6ed948d57ca7ae28b1f26271b4e8ef82ed62efbb7de761476584fb6ab2df6
--
-- The merge-group cancel's record of the runs of its workflows on merge queue branches, each as
-- the newest workflow_run webhook of the run named it. The delivery intake writes a run's row from
-- each such envelope of a repository and workflow DISPATCH_MERGE_GROUP_CANCELS names, and the
-- cancel worker reads the rows to choose which runs it reads from GitHub by their IDs: every fact
-- its decision reads comes from those reads, never from a row. Package
-- internal/dispatch/mergewindow/cancel holds every statement on the table.
--
--   repo, workflow     the list's entry: the repository, lowercased, and its workflow file.
--   run_id             the run.
--   run_attempt        the attempt the newest envelope named.
--   event              the run's trigger event, as GitHub names it.
--   head_branch        the run's gh-readonly-queue branch, with no refs/heads/.
--   head_sha           the run's head commit.
--   status             the run's status as the newest envelope named it.
--   updated_at         GitHub's updated_at of the run as the newest envelope named it.
--   received_at        when Dispatch wrote the row last.
--
-- One new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (internal/dispatch/store/README.md,
-- "Rolling releases"). A release that brings the recorded runs to a cancel already on applies this
-- migration before any of its processes serves: at each process's boot or, where that release has
-- `envoy-dispatch migrate` and the deployment runs it before the rollout (DISPATCH_MIGRATE_STEP
-- on), in that run. While it rolls, a process of the build before records no run, so a run
-- whose deliveries such a process took has no row: an event lists the runs from GitHub where that
-- run is its asking run, or the run of a destroyed head no other row names, and otherwise leaves
-- that run to CI, as for a lost delivery. A rollback to that build leaves the table, which that
-- build neither reads nor writes.
-- replaces: 20261216092429_merge_group_cancel_runs.up.sql sha256:77cc8fa1d8179faf024c825bdff9dc56dd5668877b708df18adbd8553f489e34
create table merge_group_cancel_runs (
    repo text not null,
    workflow text not null,
    run_id bigint not null,
    -- GitHub's run_attempt is an API integer counter, distinct from the int64 run ID.
    -- https://docs.github.com/en/rest/actions/workflow-runs#get-a-workflow-run-attempt
    -- squawk-ignore prefer-bigint-over-int
    run_attempt integer not null,
    event text not null,
    head_branch text not null,
    head_sha text not null,
    status text not null,
    updated_at timestamptz not null,
    received_at timestamptz not null,
    primary key (repo, workflow, run_id)
);

-- The runs of one branch and head: the worker's read of a destroyed group's runs and of an asking
-- run.
create index merge_group_cancel_runs_head on merge_group_cancel_runs (repo, workflow, head_branch, head_sha);
