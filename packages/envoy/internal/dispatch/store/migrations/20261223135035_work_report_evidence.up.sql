CREATE TABLE work_report_evidence (
    evidence_id uuid PRIMARY KEY,
    issue_key text NOT NULL,
    report_id uuid NOT NULL,
    task_id text NOT NULL,
    work_round bigint NOT NULL,
    repo text NOT NULL,
    number bigint NOT NULL,
    commit_sha text NOT NULL,
    run_epoch bigint NOT NULL,
    mode_epoch bigint NOT NULL,
    receipt_revision bigint NOT NULL,
    standing text NOT NULL,
    revoked boolean NOT NULL DEFAULT false,
    FOREIGN KEY (issue_key, report_id) REFERENCES work_reports(issue_key, report_id) ON DELETE CASCADE,
    UNIQUE (issue_key, report_id, task_id, repo, number)
);

CREATE INDEX work_report_evidence_subject ON work_report_evidence
    (issue_key, task_id, repo, number, run_epoch, mode_epoch, receipt_revision DESC);

CREATE TABLE work_check_round_outcomes (
    issue_key text NOT NULL,
    report_id uuid NOT NULL,
    outcome text NOT NULL,
    PRIMARY KEY (issue_key, report_id),
    FOREIGN KEY (issue_key, report_id) REFERENCES work_reports(issue_key, report_id) ON DELETE CASCADE
);
