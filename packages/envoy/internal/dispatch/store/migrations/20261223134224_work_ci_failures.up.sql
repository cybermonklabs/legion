CREATE TABLE work_ci_failures (
    issue_key text NOT NULL,
    task_id text NOT NULL,
    source_id text NOT NULL,
    repo text NOT NULL,
    head text NOT NULL,
    check_id text NOT NULL,
    failure_link text NOT NULL,
    run_epoch bigint NOT NULL,
    mode_epoch bigint NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (issue_key, task_id, source_id, run_epoch, mode_epoch),
    FOREIGN KEY (issue_key, task_id) REFERENCES work_tasks(issue_key, task_id) ON DELETE CASCADE
);
