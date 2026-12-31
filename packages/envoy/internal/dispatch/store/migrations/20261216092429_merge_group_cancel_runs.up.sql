-- replaces: 20261216092429_merge_group_cancel_runs.up.sql sha256:13c6ed948d57ca7ae28b1f26271b4e8ef82ed62efbb7de761476584fb6ab2df6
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
