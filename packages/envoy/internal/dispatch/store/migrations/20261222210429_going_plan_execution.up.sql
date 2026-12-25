-- The old checks already prove the existing rows satisfy the widened checks.
alter table going_plans drop constraint going_plans_state_check;
alter table going_plans add constraint going_plans_state_check
  check (state in ('waiting', 'approved', 'done', 'rejected')) not valid;
alter table going_plans add column approver_kind text,
  add column approver_generation bigint,
  add column approver_expires_at timestamptz;
alter table going_plans add constraint going_plans_approver_check check (
    (approver_kind is null or approver_kind in ('sign_in', 'iap', 'header')) and
    ((approver_kind is not distinct from 'sign_in') =
      (approver_generation is not null and approver_expires_at is not null))
  ) not valid;
alter table going_plan_rows drop constraint going_plan_rows_state_check;
alter table going_plan_rows add constraint going_plan_rows_state_check
  check (state in ('waiting', 'approved', 'done', 'failed', 'skipped')) not valid;

-- A route that changes Dispatch commits its landing in the same transaction.
-- A refusal (no domain write) records the outcome under the same row key.
create table going_plan_landings (
  run_id uuid not null,
  -- squawk-ignore prefer-bigint-over-int
  plan integer not null,
  -- squawk-ignore prefer-bigint-over-int
  row integer not null,
  -- squawk-ignore prefer-bigint-over-int
  step integer not null check (step > 0),
  -- squawk-ignore prefer-bigint-over-int
  call integer not null check (call > 0),
  answer jsonb not null,
  effect jsonb,
  reversal jsonb,
  primary key (run_id, plan, row),
  unique (run_id, step, call),
  foreign key (run_id, plan, row) references going_plan_rows (run_id, plan, row) on delete cascade
);
