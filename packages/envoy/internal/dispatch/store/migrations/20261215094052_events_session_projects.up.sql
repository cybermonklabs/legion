-- 20261215094052_events_session_projects.up.sql — each proven session's act records the project it
-- acted in.
--
-- The session rule (access.SessionClause) reads session_projects: the projects each session acted
-- in, once session_projects_filled's row is written. This trigger records the pair for every event
-- inserted from this migration's commit on, whichever build inserts it, and the boot fill
-- (access.FillSessionProjects) records the pairs of the events stored before it, once.
--
-- A session acts in a project where an event's actor is that session and carries the proven mark
-- (`"kind": "session"`, `"proven": true`), or where the actor's act names it and carries the mark
-- (`"act": {"session", "session_proven": true}`): the server writes both marks only where a
-- broker-issued token proved the session (model.Actor.Proven, model.ActorAct.SessionProven). A
-- session a request body or `?session=` named carries no mark and records nothing, and neither does
-- an event of no owner (a message to a session, a priority's or a group's write). The project is
-- the event's owner's as it stands at the insert: its issue's, else its document's, else the project
-- the event names.
--
-- The `when` clause reads only the columns every build writes (actor, issue_key, artifact_id and
-- project_key), and every build since #4281 (2026-11-17) writes both marks, so an event the release
-- before inserts while this one rolls out, or after a rollback to it, records its pair too.
--
-- The pair is inserted only where no row holds it. session_projects has no unique key: two
-- transactions open at once may both record a pair, and every reader asks only whether one exists,
-- so the trigger takes no row lock and makes no writer wait on another. A row trigger, not deferred:
-- it reads the owner's project in the insert's own statement, as the event's insert reads it. It
-- announces dispatch_session_access_changed (events.SessionAccessChannel) where it wrote a pair. No
-- production path updates or deletes an event's actor or owner, so no trigger follows either.
--
-- This creates a function and one trigger. create trigger takes SHARE ROW EXCLUSIVE on events
-- under the runner's lock_timeout and holds it until the migration's transaction commits, a moment
-- later, with the version record: it waits for the transactions that are writing events, reads of
-- events go on beside it, and writes of events and schema changes of the table wait for it. It
-- neither rewrites nor refuses any row. The release before this one neither reads
-- nor names the function or the trigger, so rollback is an image rollback alone, and the trigger
-- goes on recording that release's acts.
create function events_session_projects_inserted() returns trigger language plpgsql as $$
begin
  insert into public.session_projects (session_id, project_key, first_at)
  select distinct named.session_id, owner.project_key, new.created_at
  from (select coalesce(
      (select i.project_key from public.issues i where i.key = new.issue_key),
      (select a.project_key from public.artifacts a where a.id = new.artifact_id),
      new.project_key) as project_key) owner
  cross join (values
      (case when new.actor->>'kind' = 'session' and new.actor->'proven' = 'true'::jsonb then new.actor->>'id' end),
      (case when new.actor->'act'->'session_proven' = 'true'::jsonb then new.actor->'act'->>'session' end)
    ) as named (session_id)
  where named.session_id ~ '\S' and owner.project_key <> ''
    and not exists (
      select 1 from public.session_projects held
      where held.session_id = named.session_id and held.project_key = owner.project_key);
  if found then
    perform pg_notify('dispatch_session_access_changed', '');
  end if;
  return null;
end;
$$;

create trigger events_session_projects_inserted
  after insert on events
  for each row
  when (false and (new.issue_key is not null or new.artifact_id is not null or new.project_key is not null)
    and ((new.actor->>'kind' = 'session' and new.actor->'proven' = 'true'::jsonb)
      or new.actor->'act'->'session_proven' = 'true'::jsonb))
  execute function events_session_projects_inserted();
