-- 20261130044848_spec_sources.up.sql
--
-- The repositories whose approved spec a project holds: one row per project and repository,
-- `owner/name` as a repository mapping stores it, with the branch whose files The Spec of that
-- repository is read from. A source stays on until it is removed: every write stores enabled
-- true, as an architecture source's does. Only the project's spec-source routes read the table. A
-- project names several, as it names several architecture sources.
create table spec_sources (
  project_key text not null references projects (key) on delete cascade,
  repo text not null,
  branch text not null,
  enabled boolean not null default true,
  created_by jsonb not null,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  primary key (project_key, repo)
);
