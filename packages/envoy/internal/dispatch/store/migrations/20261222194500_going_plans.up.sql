-- A proposal is one plan per run step. Rows and the plan frame commit together.
create table going_plans (
  run_id uuid not null references going_runs (id) on delete cascade,
  -- squawk-ignore prefer-bigint-over-int
  plan integer not null check (plan > 0),
  -- squawk-ignore prefer-bigint-over-int
  step integer not null check (step > 0),
  state text not null check (state = 'waiting'),
  summary text not null,
  version text not null,
  proposal jsonb not null,
  primary key (run_id, plan),
  unique (run_id, step)
);

create table going_plan_rows (
  run_id uuid not null,
  -- squawk-ignore prefer-bigint-over-int
  plan integer not null,
  -- squawk-ignore prefer-bigint-over-int
  row integer not null check (row >= 0),
  -- Keep the reviewed JSON's key order so the saved version can be recomputed.
  change json not null,
  -- squawk-ignore prefer-bigint-over-int
  needs integer[] not null,
  state text not null check (state = 'waiting'),
  shown json not null,
  primary key (run_id, plan, row),
  foreign key (run_id, plan) references going_plans (run_id, plan) on delete cascade
);
