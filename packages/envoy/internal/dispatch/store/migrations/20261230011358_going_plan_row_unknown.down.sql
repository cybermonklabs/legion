update going_plan_rows set state = 'failed' where state = 'unknown';
alter table going_plan_rows drop constraint going_plan_rows_state_check;
alter table going_plan_rows add constraint going_plan_rows_state_check
  check (state in ('waiting', 'approved', 'done', 'failed', 'skipped')) not valid;
