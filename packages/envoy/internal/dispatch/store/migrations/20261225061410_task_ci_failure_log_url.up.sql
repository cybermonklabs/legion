alter table check_states
    add column ci_result_id text,
    add column ci_log_url text;

alter table workflow_task_ci_failures
    add column ci_result_id text,
    add column log_url text;
