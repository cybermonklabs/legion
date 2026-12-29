-- replaces: 20261225081157_workflow_task_carried_heads.up.sql sha256:8b5b08d0d2641c7c517f8da942432df94853d8bed4c8fe1e52d64c307f47c499
CREATE TABLE workflow_task_carried_heads (
    issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
    receipt_id uuid NOT NULL REFERENCES workflow_run_reports(id) ON DELETE CASCADE,
    repository text NOT NULL,
    -- pull_request holds a pull_request_heads number, which is integer.
    -- squawk-ignore prefer-bigint-over-int
    pull_request integer NOT NULL,
    base_ref text NOT NULL,
    base_sha text NOT NULL,
    head_sha text NOT NULL,
    PRIMARY KEY (issue_key, repository, pull_request, base_ref, head_sha, receipt_id)
);
