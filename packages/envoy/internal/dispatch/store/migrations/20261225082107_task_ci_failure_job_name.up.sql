alter table check_states
    add column ci_job_name text;

alter table workflow_task_ci_failures
    add column job_name text;
