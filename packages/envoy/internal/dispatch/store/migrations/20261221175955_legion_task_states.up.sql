-- Keep the daemon's latest task states apart from the versioned plan it took.
create table legion_task_states (
  issue_key text primary key references issues(key) on delete cascade,
  plan_generation bigint not null check (plan_generation > 0),
  seq bigint not null check (seq > 0),
  revision bigint not null default 1 check (revision > 0),
  states jsonb not null check (jsonb_typeof(states) = 'object')
);
