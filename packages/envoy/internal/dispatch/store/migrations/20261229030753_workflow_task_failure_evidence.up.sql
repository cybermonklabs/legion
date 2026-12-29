alter table workflow_run_reports add column failed_input_attempts uuid[];

alter table workflow_task_failure_rounds
    add column observed_ci jsonb not null default '[]'::jsonb;
