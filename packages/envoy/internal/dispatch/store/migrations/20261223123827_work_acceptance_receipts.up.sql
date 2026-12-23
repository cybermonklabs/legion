CREATE TABLE work_acceptance_receipts (
    receipt_revision bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    evidence_id uuid NOT NULL UNIQUE,
    issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
    task_id text NOT NULL,
    repo text NOT NULL,
    number bigint NOT NULL,
    accepted_commit text NOT NULL,
    work_round bigint NOT NULL,
    run_epoch bigint NOT NULL,
    mode_epoch bigint NOT NULL,
    author jsonb NOT NULL,
    standing text NOT NULL DEFAULT 'holds'
);

CREATE INDEX work_acceptance_receipt_latest ON work_acceptance_receipts
    (issue_key, repo, number, run_epoch, mode_epoch, receipt_revision DESC);
