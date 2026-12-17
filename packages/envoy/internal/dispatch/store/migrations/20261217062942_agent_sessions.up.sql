-- 20261217062942_agent_sessions.up.sql — the session's own row: the one project a proven credential
-- holds it to, and the private projects its newest proven token lists.
--
-- A session belongs to a project when its proven credential is held to one: a broker token scoped
-- to one named project, which every Legion daemon's and worker's token is, or a limited member's
-- token whose list names exactly one project. api.recordSessionProject writes the row for each
-- session a proven broker token names: project_key once, from such a token, and never changed after;
-- listed_projects, listed_at and listed_until (when that token expires) from the newest token: a
-- token writes them only where it expires no earlier than the one that wrote them, so a token issued
-- earlier that reaches a server late changes nothing. A session no proven token held to one
-- project has a row with a null project_key, or no row if no proven token ever named it, and the
-- rows that session owns are owned by
-- `session:<id>`. store.FillKeys places each session stored before this migration that the proven
-- project records place in exactly one project (project_controllers.session and published_session,
-- and issue_role_holders rows with daemon_proven, through their issue's project).
--
-- agent_sessions_id_project is the target of the composite foreign keys (session_id, project_key)
-- that the session tables take in their flip slice; Postgres takes a unique, non-partial index on
-- the referenced columns as a foreign key's target. A null project_key is distinct from every other,
-- so a session of no project holds no second key.
--
-- Its row security is 20261217062943's, in its stored-key form from the start.
--
-- This creates a new table and its index. It reads, rewrites and refuses no existing row, and the
-- release before names it nowhere, so a rollback is an image rollback.
create table agent_sessions (
    id text primary key check (id <> ''),
    project_key text references projects (key),
    listed_projects text[] not null default '{}',
    first_at timestamptz not null default now(),
    listed_at timestamptz,
    listed_until timestamptz
);

-- This migration creates the table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create unique index agent_sessions_id_project on agent_sessions (id, project_key);
