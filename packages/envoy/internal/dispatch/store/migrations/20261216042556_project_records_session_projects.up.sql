-- 20261216042556_project_records_session_projects.up.sql — a record of a project that names a
-- session places that session in the project.
--
-- session_projects is what the session rule reads (access.SessionClause): the projects each
-- session works in. Migration 20261215094052 places the session of each event a credential proved,
-- and access.FillSessionProjects places the stored ones at the first boot. A session can also work
-- in a project without writing an event there: a project's daemon binds it as the project's
-- controller, an issue's role is claimed for it, a check result, its retraction or a writing check
-- records it as the session that acted, or a delivery pull request names it among the sessions
-- that wrote the branch. Each of those records says the session works in that project, so each
-- places the pair here, in the transaction that writes the record, as the events trigger does,
-- and the first boot's fill places the pairs of the records stored before, beside the events', in
-- the same transaction that empties the table (access.FillSessionProjects), so the fill keeps
-- every pair a trigger placed before it ran.
--
-- Without the pair, a reader of the project that is not an open member - a project-scoped
-- credential, a restricted member - is told nothing of the session, since the session rule passes
-- a session to such a reader by its pairs, and only where it has none by the projects the
-- listener record lists for it (session_clause_visible, migration 20261121165416), which a
-- session the listener has not answered for lacks. The daemon that publishes a controller binding
-- reads back its own answer with
-- the session blanked. With the pair, that reader is answered the session, and a reader that does
-- not see the project is still not, once the project is private.
--
-- The records that name a session and place nothing, each for its own reason:
--   issue_sessions        every session an event names, the unproven ones included (its trigger,
--                         migration 20261204124951, reads actor->>'kind' alone). A pair decides
--                         who sees a session, and nothing proves such a session acted where its
--                         event says, so the events trigger and the fill both place a proven act
--                         alone, and this follows them.
--   artifacts.session_id  a session's own conversation artifact, which belongs to no project
--                         (artifacts_one_owner, migration 0071).
--   the delivery and subscription records (ask_followers, comment_thread_follows,
--                         comment_deliveries, comment_fallback_copies, comment_mentions,
--                         message_deliveries, delivery_session_group_members, the user_agent_*
--                         reads, session_titles, route_roster): each records what was sent to a
--                         session or what it read, not work it did in a project. What such a
--                         session reaches is the listener record and its token's list
--                         (session_reached_projects), which the rule reads already.
--   projects.proven_sessions  a setting of the project, not a session.
--
-- Each trigger inserts a pair only where no committed row holds it, and announces
-- dispatch_session_access_changed (events.SessionAccessChannel) where it wrote one. session_projects
-- has no unique key, so two transactions open at once may both record a pair and every reader asks
-- only whether one exists: the triggers take no row lock of their own and make no writer wait.
--
-- This creates one function per table and its trigger, and touches no existing row. Each
-- create trigger takes SHARE ROW EXCLUSIVE on its table until this migration's transaction
-- commits, a moment later: reads go on beside it, and writes of that table wait for it. The
-- release before this one neither reads nor names these functions, so rollback is an image
-- rollback alone, and the triggers go on placing that release's records.
create function place_session_project(session_id text, project_key text) returns void language plpgsql as $$
begin
  if session_id is null or session_id !~ '\S' or project_key is null or project_key = '' then
    return;
  end if;
  insert into public.session_projects (session_id, project_key)
  select place_session_project.session_id, place_session_project.project_key
  where not exists (
    select 1 from public.session_projects held
    where held.session_id = place_session_project.session_id
      and held.project_key = place_session_project.project_key);
  if found then
    perform pg_notify('dispatch_session_access_changed', '');
  end if;
end;
$$;

-- The controller binding: the session a project's daemon published as the project's controller,
-- and the session of the daemon's last publication, which the record keeps through a manual clear.
create function project_controllers_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(new.session, new.project_key);
  perform public.place_session_project(new.published_session, new.project_key);
  return null;
end;
$$;

create trigger project_controllers_session_projects
  after insert or update of session, published_session, project_key on project_controllers
  for each row execute function project_controllers_session_projects();

-- A role of an issue claimed for a session: the person-held rows (issue_role_holders) and the
-- session-held rows (issue_role_session_holders) alike.
create function issue_role_holders_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(
    new.session, (select project_key from public.issues where key = new.issue_key));
  return null;
end;
$$;

create trigger issue_role_holders_session_projects
  after insert or update of session, issue_key on issue_role_holders
  for each row execute function issue_role_holders_session_projects();

create trigger issue_role_session_holders_session_projects
  after insert or update of session, issue_key on issue_role_session_holders
  for each row execute function issue_role_holders_session_projects();

-- A check result: the session that ran the check on the issue.
create function check_results_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(
    new.session, (select project_key from public.issues where key = new.issue_key));
  return null;
end;
$$;

create trigger check_results_session_projects
  after insert or update of session, issue_key on check_results
  for each row execute function check_results_session_projects();

-- A check result's retraction: the session that retracted it, which need not be the one that
-- recorded it, in the project of the result's issue.
create function check_result_retractions_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(new.session, (
    select i.project_key from public.check_results r join public.issues i on i.key = r.issue_key
    where r.id = new.result_id));
  return null;
end;
$$;

create trigger check_result_retractions_session_projects
  after insert or update of session, result_id on check_result_retractions
  for each row execute function check_result_retractions_session_projects();

-- A spec check result and a writing check event: each names its project itself.
create function spec_check_results_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(new.session, new.project_key);
  return null;
end;
$$;

create trigger spec_check_results_session_projects
  after insert or update of session, project_key on spec_check_results
  for each row execute function spec_check_results_session_projects();

create function writing_check_events_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(new.act_session, new.project);
  return null;
end;
$$;

create trigger writing_check_events_session_projects
  after insert or update of act_session, project on writing_check_events
  for each row execute function writing_check_events_session_projects();

-- A delivery pull request: each session its commits name, in the project of the issue it delivers.
create function delivery_pull_requests_session_projects() returns trigger language plpgsql as $$
declare
  named text;
begin
  foreach named in array new.sessions loop
    perform public.place_session_project(
      named, (select project_key from public.issues where key = new.issue_key));
  end loop;
  return null;
end;
$$;

create trigger delivery_pull_requests_session_projects
  after insert or update of sessions, issue_key on delivery_pull_requests
  for each row execute function delivery_pull_requests_session_projects();
