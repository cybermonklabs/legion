-- Null tested_head preserves the interpretation of receipts accepted by older writers.
-- An empty tested_head records that the native report had no tested revision at acceptance.
alter table workflow_run_reports
    add column tested_head text,
    add column failed_checks text[],
    add column testing_notice_due_at timestamptz;
