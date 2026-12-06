-- 20261130192219_session_token_projects.up.sql — the project list of each session's latest-expiring broker-issued token.
--
-- A session is shown a private project only where its credential's list names it
-- (access.SessionSeesProjectClause). The listener's answer carries that list for each session it
-- lists (route_roster_session_projects), but a session the stored answer does not list - one
-- stopped or gone, or one whose pod was released past the listener's window - has no list there.
-- So Dispatch records here, for each session, the list of a broker-issued token that proved it:
-- which tokens record one is api's recordSessionToken, the order of the writes is
-- access.RecordTokenProjects, and how the list is read is access.SessionSeesProjectClause.
--
-- projects is the token's list, '{}' for a token that lists none, which is a list that names
-- nothing, never no list. token_expires_at is that token's expiry, the 'exp' of the broker's
-- introspection answer, which orders the writes. The table holds one row a session, keyed by
-- session_id, which the write replaces. That write is a statement of its own on the system store,
-- holding no issue's lock, so the key makes no writer wait on another's open transaction while it
-- holds one, the reason session_owners has no unique key.
--
-- Row security as on the other tables of a session's rows (class S,
-- 20261128165637_row_security_sessions): enabled, not forced, with one policy named viewer, for all
-- commands and to public, through dispatch_session_visible. dispatch_app takes its privileges on
-- the table from the request role's migration (*_dispatch_app_role), which runs after this one
-- and grants it every table of schema public. store.RowSecurityClasses classes the table.
--
-- This creates a new table, its key's index and its policy, and touches no existing table. It
-- neither rewrites nor refuses any existing row, and the census answers 0. The release before this
-- one neither reads nor writes the table, so rollback is an image rollback alone. Until a session's
-- next request under a broker-issued token records its list, a session the listener does not list
-- is shown the public projects alone.
create table session_token_projects (
    session_id text primary key check (session_id <> ''),
    projects text[] not null,
    token_expires_at timestamptz not null,
    recorded_at timestamptz not null default now()
);

alter table public.session_token_projects enable row level security;
create policy viewer on public.session_token_projects for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_token_projects.session_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_session_visible(session_token_projects.session_id));
