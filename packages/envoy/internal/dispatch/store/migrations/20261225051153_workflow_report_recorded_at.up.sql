-- Give new receipts a recording time without dating older receipts at rollout.
alter table workflow_run_reports add column recorded_at timestamptz;
alter table workflow_run_reports alter column recorded_at set default statement_timestamp();
