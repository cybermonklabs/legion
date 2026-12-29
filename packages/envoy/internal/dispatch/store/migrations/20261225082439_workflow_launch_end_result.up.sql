-- Keep the exact checkout failure and the readiness revision Dispatch compared for a launch.
alter table workflow_run_launches
    add column end_result text,
    add column readiness_revision bigint;
