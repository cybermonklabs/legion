-- 20261130192219_session_token_projects.up.sql — the project list of each session's latest-expiring broker-issued token.
--
-- A session is shown a private project only where its credential's list names it
-- (access.SessionSeesProjectClause). The listener's answer carries that list for each session it
-- lists (route_roster_session_projects), but a session the stored answer does not list - one
-- stopped or gone, or one whose pod was released past the listener's window - has no list there.
-- So Dispatch records here, for each session, the list of the broker-issued token that expires
-- last among those that proved it: the API writes it before the request's work, for every
-- broker-issued token, one that names a service and no person included (api's
-- recordSessionToken, through access.RecordTokenProjects). A token that expires later than the
-- one whose list the row holds replaces the list, and one that expires at the same time or
-- earlier changes nothing, so every Dispatch process leaves the newest token's list whatever
-- order its requests arrive in. A token whose introspection answer names no expiry records
-- nothing. Where the stored listener answer does not list a session, this list decides which
-- private projects the session is shown, whether a person is tied to it or not and whether or not
-- its token has expired since, and a session with neither list is shown the public projects alone.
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
-- commands and to public, through dispatch_session_visible. dispatch_app holds its privileges
-- through the default privileges of 20261130162127_dispatch_app_role. store.RowSecurityClasses
-- classes the table.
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
