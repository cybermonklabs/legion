-- replaces: 20261103170923_legion_state.up.sql sha256:3c269694bedf2afc1a5c20b1cb964536e70c8d6996b377645d6b99b04fbcc6bc
-- replaces: 20261103170923_legion_state.up.sql sha256:e3c5f1a25cb12b2b5806bbfa45780156a3e95dcfc476f521ce267492aa7516e0
-- replaces: 20261103170923_legion_state.up.sql sha256:2da432f9899adbf8357a63fca061ed7f44fef77fcc7cd161fb5367d48ef08019
-- replaces: 20261103170923_legion_state.up.sql sha256:3be3d10ab852671d2630d651904028f1beccbf4a8dcb752c6692487369940f47
create table legion_settings (
  project text primary key references projects(key) on delete cascade,
  state_url text not null,
  created_by jsonb not null,
  updated_at timestamptz not null default now()
);

create table legion_reads (
  id bigserial primary key,
  project text not null references projects(key) on delete cascade,
  read_at timestamptz not null default now(),
  ok boolean not null,
  error text,
  bytes integer not null default 0 check (bytes >= 0),
  check (ok = (error is null))
);

create index legion_reads_project_read_at on legion_reads (project, read_at desc, id desc);

create table legion_observations (
  id bigserial primary key,
  project text not null references projects(key) on delete cascade,
  issue_key text not null,
  field text not null,
  value jsonb not null,
  observed_at timestamptz not null default now()
);

create unique index legion_observations_point on legion_observations (project, issue_key, field, observed_at);

create index legion_observations_project_observed_at on legion_observations (project, observed_at);
