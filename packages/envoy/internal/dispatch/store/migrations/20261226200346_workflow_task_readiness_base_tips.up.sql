-- The native workflow compares the immediate base of a readiness observation to its last known tip.
create table workflow_task_readiness_base_tips (
    repo text not null,
    base_ref text not null,
    sha text,
    observed_at timestamptz not null,
    primary key (repo, base_ref)
);
