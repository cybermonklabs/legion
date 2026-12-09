-- pgmigrate:supersedes 20261201015904_project_controllers.up.sql sha256:a686b0aaf1556d3a4c7806682530f4c804d5a44a01eadef5e1f6e3ba6db3cda1
-- One controller record per project. The daemon's latest revision and intent
-- survive manual clears. A null revision means no publication was accepted.
-- A revision can be recorded before the first change to the visible session.
create table if not exists project_controllers (
  project_key text primary key references projects(key) on delete cascade,
  session text check (session is null or btrim(session) <> ''),
  written_at timestamptz,
  publication_revision bigint check (publication_revision >= 0),
  published_session text
);
