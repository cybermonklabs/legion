-- 20261202060310_events_session_title_owner.up.sql — events_session_title, the trigger function
-- that keeps session_titles in step with events, runs as its owner (plan D5, INFRA-6168).
--
-- events_session_title (20261117100015) is the function of a constraint trigger on events, deferred
-- to the commit: for each event of a session actor whose origin carries a session_title it upserts
-- that session's row of session_titles. session_titles has row security
-- (20261128165637_row_security_sessions), and its policy is the session rule alone,
-- dispatch_session_visible(session_id). While a project is private, a session that a shared-token
-- request names in its body is seen by no viewer but its own (access.SessionClause), and that
-- request's viewer is the shared token's. The dispatch client stamps the session's title on the
-- actor of every write it sends (toolActor,
-- packages/envoy-client/src/dispatch-commands/command-context.ts). So, run as its invoker, the
-- function's upsert failed the policy's WITH CHECK at the commit (42501), and every write of such
-- a session that appends an event was rolled back whole, a write on a public project included.
--
-- The row is the session's own record of its own write: its key is the session the event's actor
-- names, which the request's route accepted as its actor, and its values are that actor's title
-- and the event's created_at. So the function is replaced as security definer, with search_path
-- pinned to pg_catalog, public and session_titles named by its schema, as the other owner-run
-- functions of this release are (20261128165628_row_security_functions): the table's owner
-- bypasses row security, which is not forced, so the upsert writes the row whatever the writer's
-- viewer sees. The body is the one it replaces. It writes only the session_titles row of the
-- session the event's actor names, reads no other row, and returns nothing to the statement that
-- fired it. Reads are unchanged: session_titles' policy judges every read as before, so a viewer
-- the session rule does not admit reads no title. store's
-- TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how the function runs, and
-- api's TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic sends every write route a
-- titled actor.
--
-- CREATE OR REPLACE FUNCTION writes the function's row of pg_proc alone, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). It takes no lock on events or on
-- session_titles, and it leaves the trigger as it is, which names the function by its oid, so no
-- insert of an event waits for this migration and none runs without the trigger. It neither reads,
-- rewrites nor refuses any row, and the census answers 0. The release before this one runs as the
-- owner, for whom the function writes the row it wrote before, so rollback is an image rollback
-- alone.
--
-- It names no role, so it comes before 20261202060312_dispatch_app_role, which stays the last
-- migration of this release.

create or replace function public.events_session_title() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  insert into public.session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
