-- Store command-bar runs, the steps and events they produce, and grants that identify who acts.
-- Register the highest saved run shape each server process can work.
--
-- These tables are new, so their indexes need no concurrent build or backfill.
create table going_runs (
  id uuid primary key,
  author_login text not null,
  words text not null,
  context jsonb,
  issues text[] not null default '{}',
  created_at timestamptz not null default now(),
  finished_at timestamptz,
  conversation_id uuid,
  continues uuid references going_runs (id) on delete cascade,
  level text check (level in ('fast', 'standard', 'deep')),
  mode text check (mode in ('ask', 'auto_review')),
  state text check (state in ('queued', 'working', 'waiting', 'done', 'stopped', 'failed')),
  stop_reason text,
  -- squawk-ignore prefer-bigint-over-int
  shape integer,
  lease_token uuid,
  lease_owner text,
  lease_ends_at timestamptz,
  budget_used jsonb not null default '{"calls": 0, "working_ms": 0, "tokens": 0}',
  -- squawk-ignore prefer-bigint-over-int
  kills integer not null default 0,
  kind text check (kind in ('new_issue')),
  line text check (line in ('ask', 'do', 'file')),
  client text,
  caller_kind text,
  caller_id text,
  first_step_at timestamptz,
  first_text_at timestamptz
);

create index going_runs_author_created on going_runs (author_login, created_at desc);
create index going_runs_created on going_runs (created_at);
create index going_runs_ready on going_runs (created_at) where state in ('queued', 'working');
create index going_runs_conversation on going_runs (conversation_id, created_at desc);
create index going_runs_continues on going_runs (continues);

create table going_run_steps (
  run_id uuid not null references going_runs (id) on delete cascade,
  -- squawk-ignore prefer-bigint-over-int
  step integer not null,
  kind text not null,
  body jsonb not null,
  note text not null,
  created_at timestamptz not null default now(),
  whole text,
  primary key (run_id, step)
);

create table going_run_events (
  run_id uuid not null references going_runs (id) on delete cascade,
  sequence bigint not null check (sequence > 0),
  name text not null,
  data jsonb not null,
  created_at timestamptz not null default now(),
  primary key (run_id, sequence)
);

create table going_run_grants (
  run_id uuid primary key references going_runs (id) on delete cascade,
  kind text not null check (kind in ('sign_in', 'iap', 'token', 'header')),
  login text not null,
  generation bigint,
  expires_at timestamptz,
  token_id uuid references agent_tokens (id) on delete cascade,
  granted_at timestamptz not null default now()
);

-- Take the registry's AccessExclusiveLock after the grant foreign key, so a wait on
-- agent_tokens cannot block registry reads. The nullable column rewrites no row. Old servers
-- name the columns they write, so their registrations still work and leave the shape null.
alter table server_processes
  -- squawk-ignore prefer-bigint-over-int
  add column going_run_shape integer;
