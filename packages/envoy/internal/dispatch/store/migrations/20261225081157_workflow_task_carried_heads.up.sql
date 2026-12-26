CREATE TABLE workflow_task_carried_heads (
    issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
    receipt_id uuid NOT NULL REFERENCES workflow_run_reports(id) ON DELETE CASCADE,
    repository text NOT NULL,
    pull_request integer NOT NULL,
    base_ref text NOT NULL,
    base_sha text NOT NULL,
    head_sha text NOT NULL,
    PRIMARY KEY (issue_key, repository, pull_request, base_ref, head_sha, receipt_id)
);
