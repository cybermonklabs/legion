-- 20261216085345_session_listed_projects.up.sql — the projects each session's broker-issued token
-- listed, which a switch to private records as reached.
--
-- A request under a broker-issued token records each private project of the token's list as one
-- the session reached (session_reached_projects, access.RecordListedReach), which the session
-- content rule reads. A project of the list that is public then and private later is the same
-- fact from the switch on: the session's credential still reads it. So the request records every
-- project of the list here once, public ones included (access.RecordListedProjects), and the
-- projects table's switch-to-private trigger (record_project_made_private) records the project as
-- reached for every session whose list names it, as it already does for every session whose stored
-- listener list names it. The process then needs to send neither write again for that session,
-- whatever later turns private.
--
-- The two are ordered by a transaction advisory lock keyed on the project
-- (hashtext('dispatch-session-listed'), hashtext(key)): the request's insert takes it shared for
-- each listed key, and the switch's trigger takes it exclusive before it reads this table, in a
-- statement of its own, so it reads every list a request committed before it, and a request that
-- comes after waits for the switch to commit and records the project as reached in its next
-- statement, which reads the project as private.
--
-- Its function body is access.projectMadePrivateFunctionBody as that renders it:
-- access.TestTheMadePrivateTriggerIsTheBodyGoRenders fails while the function a migrated database
-- holds differs from that text. It names every table by its schema and sets no search_path.
--
-- This creates a new table and its indexes, and replaces the function of an existing trigger,
-- which takes no lock on a table. The release before neither reads nor writes the table and
-- records each request's private projects itself, on each request; its function body read the
-- listener record alone, so rollback is an image rollback alone, which leaves the trigger reading
-- a table that release does not write.
create table session_listed_projects (
    session_id text not null check (session_id <> ''),
    project_key text not null check (project_key <> ''),
    first_at timestamptz not null default now()
);

create index session_listed_projects_pair on session_listed_projects (session_id, project_key);
create index session_listed_projects_project on session_listed_projects (project_key);

create or replace function public.record_project_made_private() returns trigger language plpgsql as $$
begin
	perform pg_advisory_xact_lock(hashtext('dispatch-session-listed'), hashtext(new.key));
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
