-- No row means the deployment's existing environment remains authoritative.
-- Old servers ignore this new table during a rolling deployment.
create table new_issue_settings (
  singleton boolean primary key default true check (singleton),
  label text not null,
  session text not null,
  updated_by jsonb not null,
  updated_at timestamptz not null default now()
);
