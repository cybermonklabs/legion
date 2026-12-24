CREATE TABLE work_acceptance_receipts (
    receipt_revision bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    evidence_id uuid UNIQUE,
    issue_key text NOT NULL REFERENCES issues(key) ON DELETE CASCADE,
    task_id text NOT NULL,
    repo text,
    number bigint,
    accepted_commit text NOT NULL,
    work_round bigint NOT NULL,
    run_epoch bigint NOT NULL,
    mode_epoch bigint NOT NULL,
    author jsonb NOT NULL,
    standing text NOT NULL DEFAULT 'holds',
    standing_head text,
    CHECK ((evidence_id IS NOT NULL AND repo IS NOT NULL AND number IS NOT NULL) OR
           (evidence_id IS NULL AND repo IS NULL AND number IS NULL AND standing = 'unread'))
);

CREATE INDEX work_acceptance_receipt_latest ON work_acceptance_receipts
    (issue_key, repo, number, run_epoch, mode_epoch, receipt_revision DESC);
