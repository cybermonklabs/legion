-- 20261216085345_session_listed_projects.up.sql — the projects each session's broker-issued token
-- listed, which a switch to private records as reached.
--
-- A request under a broker-issued token records each private project of the token's list as one
-- the session reached (session_reached_projects, access.RecordListedReach), which the session
-- content rule reads. A project of the list that is public then and private later is the same
-- fact from the switch on: the session's credential may still read it. So the request records every
-- project of the list here once, public ones included (access.RecordListedProjects), and the
-- projects table's switch-to-private trigger (record_project_made_private) records the project as
-- reached for every session whose list names it, as it already does for every session whose stored
-- listener list names it. The process then needs to send neither write again for that session,
-- whatever later turns private.
--
-- The two are ordered by one transaction advisory lock, (hashtext('dispatch-session-listed'), 0):
-- the request's insert takes it shared, and the switch's trigger takes it exclusive before it reads
-- this table, in a statement of its own. Under READ COMMITTED, which takes a snapshot per
-- statement, the switch therefore reads every list a request committed before it, and a request
-- that comes after waits for the switch to commit and records the project as reached in its next
-- statement, which reads the project as private. Under a fixed snapshot (REPEATABLE READ or
-- SERIALIZABLE) the switch's read would miss a list committed while it waited on the lock, so the
-- function refuses to run at any other level, as the repository's other lock-then-read triggers do
-- (priority_members_recompute, migration 20261203101732). One key for every project, so a
-- transaction that switches several projects cannot deadlock with a list that names them.
--
-- Its function body is access.projectMadePrivateFunctionBody as that renders it:
-- access.TestTheMadePrivateTriggerIsTheBodyGoRenders fails while the function a migrated database
-- holds differs from that text. It names every table by its schema and sets no search_path.
--
-- This creates a new table and its indexes, and replaces the function of an existing trigger,
-- which takes no lock on a table. Every release before this one neither reads nor writes the table,
-- and the function it replaces read the listener record alone. The release before records neither
-- a token's list nor its reach: no code of it calls access.RecordListedReach. A rollback is an
-- image rollback alone: the table and this function stay, the release rolled back to records no
-- list and no reach, as it records none today, and a switch made meanwhile still records the lists
-- this release wrote.
create table session_listed_projects (
    session_id text not null check (session_id <> ''),
    project_key text not null check (project_key <> ''),
    first_at timestamptz not null default now()
);

create index session_listed_projects_pair on session_listed_projects (session_id, project_key);
create index session_listed_projects_project on session_listed_projects (project_key);

create or replace function public.record_project_made_private() returns trigger language plpgsql as $$
begin
	if pg_catalog.current_setting('transaction_isolation') <> 'read committed' then
		raise exception 'record_project_made_private requires READ COMMITTED isolation (got %): under a fixed snapshot its read of the token lists would miss one committed while it waited on the listed-projects lock', pg_catalog.current_setting('transaction_isolation')
			using errcode = 'object_not_in_prerequisite_state';
	end if;
	perform pg_advisory_xact_lock(hashtext('dispatch-session-listed'), 0);
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	insert into public.session_reached_projects (session_id, project_key)
	select distinct listed.session_id, new.key
	from public.session_listed_projects listed
	where listed.project_key = new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = listed.session_id and recorded.project_key = new.key);
	return null;
end
$$;
