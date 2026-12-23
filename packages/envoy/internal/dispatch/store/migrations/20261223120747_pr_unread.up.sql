ALTER TABLE work_pr_finalized ADD COLUMN unread_reason text;

CREATE INDEX work_pr_finalized_unread ON work_pr_finalized (repo, number)
    WHERE outcome = 'unread';
