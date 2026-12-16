-- 20261216042556_project_records_session_projects.up.sql — a record of a project that names a
-- session a credential proved places that session in the project.
--
-- session_projects is what the session rule reads (access.SessionClause): the projects each
-- session works in. Migration 20261215094052 places the session of each event a credential proved,
-- and access.FillSessionProjects places the stored ones at the first boot. A session can also work
-- in a project without writing an event there: a project's daemon binds it as the project's
-- controller or names it as the holder of an issue's role, or a check result, its retraction or a
-- spec check records it as the session that acted. Each of those records places the pair here, in
-- the transaction that writes the record, as the events trigger does, and the first boot's fill
-- places the pairs of the stored controller bindings, check results, retractions and spec checks,
-- beside the events', and of no stored role holder (below). The fill removes no pair, so it keeps
-- every pair a trigger placed before it ran.
--
-- A pair decides who sees a session, so a record places a session only where a credential proved
-- it, as the events trigger places a proven act alone:
--   project_controllers   only the project's own Legion daemon publishes a session, on a broker
--                         token that proves the daemon's session, names the project and holds
--                         legion-status (api's putProjectController, since #6622, the same change
--                         that made the table), so every session the table names was named by the
--                         project's proven daemon. A person may only clear it.
--   issue_role_holders, issue_role_session_holders
--                         only a Legion daemon names the holders - the issue's project's, or
--                         another project's on a broker token that proves its session (api's
--                         isIssueDaemon) - and the issue's project's may do so on a credential
--                         that proves nothing (a shared token naming the daemon's session), so a
--                         write places its holders only where the request set
--                         legion.role_holders_proven for its transaction, which api's
--                         putIssueRoleHolders sets from its writer's proven mark. The release before
--                         sets nothing, so its writes place nothing, and the fill places no stored
--                         holder, as no row records how it was written.
--   check_results, check_result_retractions
--                         the session is the row's actor (api's sessionOf), and a shared token
--                         may name it in a body, so a row places it only where the stored actor is
--                         that session and carries the proven mark.
--   spec_check_results    the session is the results token's own (api's recordSpecCheckResult
--                         takes only a CI job's results token, whose session the broker issued), or
--                         Dispatch's own read of a CI-results run (specresults.ReadSession).
--
-- The records that name a session and place nothing, each for its own reason:
--   issue_sessions        every session an event names, the unproven ones included (its trigger,
--                         migration 20261204124951, reads actor->>'kind' alone). The events trigger
--                         places the proven ones.
--   writing_check_events  its act_session is the session a person's request named
--                         (api's recordRewriteRequest), which a personal token's `?session=` sets
--                         with nothing proving it. A Rewrite that starts appends ask.rewriting as
--                         the same actor, and the events trigger places its session where a
--                         credential proved it.
--   delivery_pull_requests  its sessions are the Omp-Session trailers of the pull request's
--                         commits, which their author writes. The sessions' proven acts on the
--                         issue place them.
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
-- This creates one function per row shape and a trigger per table, and touches no existing row.
-- Each create trigger takes SHARE ROW EXCLUSIVE on its table until this migration's transaction
-- commits, a moment later: reads go on beside it, and writes of that table wait for it. The
-- release before this one neither reads nor names these functions, so rollback is an image
-- rollback alone, and the triggers go on placing that release's proven records.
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

-- A role of an issue held by a session, the person-held rows (issue_role_holders) and the
-- session-held rows (issue_role_session_holders) alike, where the write proved its daemon.
create function issue_role_holders_session_projects() returns trigger language plpgsql as $$
begin
  if current_setting('legion.role_holders_proven', true) is distinct from 'on' then
    return null;
  end if;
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

-- A check result: the session that ran the check on the issue, where its stored actor proves it.
create function check_results_session_projects() returns trigger language plpgsql as $$
begin
  if new.actor->>'kind' is distinct from 'session' or new.actor->>'id' is distinct from new.session
      or new.actor->'proven' is distinct from 'true'::jsonb then
    return null;
  end if;
  perform public.place_session_project(
    new.session, (select project_key from public.issues where key = new.issue_key));
  return null;
end;
$$;

create trigger check_results_session_projects
  after insert or update of session, issue_key, actor on check_results
  for each row execute function check_results_session_projects();

-- A check result's retraction: the session that retracted it, which need not be the one that
-- recorded it, in the project of the result's issue, where its stored actor proves it.
create function check_result_retractions_session_projects() returns trigger language plpgsql as $$
begin
  if new.actor->>'kind' is distinct from 'session' or new.actor->>'id' is distinct from new.session
      or new.actor->'proven' is distinct from 'true'::jsonb then
    return null;
  end if;
  perform public.place_session_project(new.session, (
    select i.project_key from public.check_results r join public.issues i on i.key = r.issue_key
    where r.id = new.result_id));
  return null;
end;
$$;

create trigger check_result_retractions_session_projects
  after insert or update of session, result_id, actor on check_result_retractions
  for each row execute function check_result_retractions_session_projects();

-- A spec check result: the session of the results token, in the project the row names.
create function spec_check_results_session_projects() returns trigger language plpgsql as $$
begin
  perform public.place_session_project(new.session, new.project_key);
  return null;
end;
$$;

create trigger spec_check_results_session_projects
  after insert or update of session, project_key on spec_check_results
  for each row execute function spec_check_results_session_projects();
