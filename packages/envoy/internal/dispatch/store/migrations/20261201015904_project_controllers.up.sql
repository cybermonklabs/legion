-- One controller record per project. A null session records a clear; no row means
-- the project has never published a controller. Older builds do not use this table.
create table project_controllers (
  project_key text primary key references projects(key) on delete cascade,
  session text check (session is null or btrim(session) <> ''),
  written_at timestamptz not null
);
