-- Keep created_at on the event clock. Use recorded_at to order measurements after the owner lock.
-- Add the nullable column before setting its volatile default so no existing result is rewritten.
alter table check_results
    add column recorded_at timestamptz,
    add column run_branch text not null default '';
alter table check_results alter column recorded_at set default clock_timestamp();
