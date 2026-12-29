-- Keep the exact comparison evidence with its confirmed review launch.
-- Existing and retained launches have no comparison record.
alter table workflow_run_launches add column review_comparison jsonb;
