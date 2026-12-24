CREATE TABLE work_review_rounds (
    round_id uuid PRIMARY KEY,
    issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
    task_id text NOT NULL,
    request_id uuid UNIQUE REFERENCES work_session_requests(request_id) ON DELETE CASCADE,
    run_epoch bigint NOT NULL,
    mode_epoch bigint NOT NULL,
    pull_requests jsonb NOT NULL,
    state text NOT NULL,
    report_id uuid,
    verdict text,
    independent boolean,
    receipt_revision bigint,
    standing text NOT NULL DEFAULT 'unread',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (issue_key, report_id),
    FOREIGN KEY (issue_key, report_id) REFERENCES work_reports(issue_key, report_id)
);

CREATE INDEX work_review_rounds_issue_task ON work_review_rounds (issue_key, task_id, run_epoch, mode_epoch, created_at);

ALTER TABLE work_reports
    ADD COLUMN review_round_id uuid REFERENCES work_review_rounds(round_id) ON DELETE SET NULL,
    ADD COLUMN submitted_review_round_id uuid;
