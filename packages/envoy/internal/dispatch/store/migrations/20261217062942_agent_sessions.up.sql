-- 20261217062942_agent_sessions.up.sql — the session's own row: the one project a proven credential
-- holds it to, and the private projects its newest proven token lists.
--
-- A session belongs to a project when its proven credential is held to one: a broker token scoped
-- to one named project, which every Legion daemon's and worker's token is, or a limited member's
-- token whose list names exactly one project. api.recordSessionProject writes the row for each
-- session a proven broker token names: project_key once, from such a token, and never changed after;
-- listed_projects, listed_at, listed_iat and listed_token from the newest token: a token writes
-- them only where (its iat, its digest) sorts after the pair that wrote them, so a token minted
-- earlier that reaches a server late changes nothing, and two servers reading one session's tokens
-- in unlike orders end at the same row. The digest decides an exact tie the same way everywhere.
-- A token whose answer carries no iat (a broker built before oauthwire.Introspection.IssuedAt)
-- fills an empty row and replaces nothing, so no order is guessed. A session no proven token held
-- to one project has a row with a null project_key, or no row if no proven token ever named it,
-- and the rows that session owns are owned by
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
    listed_iat timestamptz,
    listed_token text
);

-- This migration creates the table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create unique index agent_sessions_id_project on agent_sessions (id, project_key);

-- dispatch_session_token_is_newer says whether a token may write the session's row's list:
-- stored_listed_at, stored_iat and stored_token are the row's, incoming_iat and incoming_token the
-- token's. A row with no list yet takes any token's. After that a token needs an iat, and its
-- (iat, digest) must sort after the stored pair; the digest decides an exact tie the same way on
-- every server. A token with no iat (a broker built before oauthwire.Introspection.IssuedAt)
-- writes nothing over a list, so no order is guessed. A row written before listed_iat existed has
-- a null stored_iat and takes the first token that carries one.
create function public.dispatch_session_token_is_newer(stored_listed_at timestamptz, stored_iat timestamptz,
	stored_token text, incoming_iat timestamptz, incoming_token text) returns boolean
language sql immutable parallel safe
as $$
	select case
		when stored_listed_at is null then true
		when incoming_iat is null then false
		when stored_iat is null then true
		else (incoming_iat, coalesce(incoming_token, '')) > (stored_iat, coalesce(stored_token, ''))
	end
$$;
