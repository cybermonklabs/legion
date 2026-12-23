-- A session placement changes the subject of the session's own events and the events of its
-- conversation files, including retained copies. A tie does not change any of those subjects.
--
-- A file event copies the file's stored subject. PostgreSQL fires each
-- agent_sessions_rekey_documents_* trigger before its agent_sessions_rekey_events_* counterpart
-- (triggers of the same kind fire in name order), so the placement trigger reads the actual
-- updated file key, including its explicit parties, and passes it to dispatch_rekey_document_events.
--
-- An event whose subject is the session itself, an event of no owner whose kind
-- dispatch_session_subject_of_event (20261219003933) gives the session it names, as
-- user_agent_state.updated is, takes the session's key (dispatch_session_owner, 20261217062945);
-- left at the key it was written with, a session's history would read in two halves split by the
-- placement's date. dispatch_rekey_session_subject_events writes the session's key now to those
-- events and their copy expiries that hold another, reading them through events_session_subject
-- (20261219003944), and re-keys a row that holds no key yet for the reason
-- dispatch_rekey_document_events does. A message's events take their message's key, which a
-- session's placement re-keys with the message (slice 6k), so this leaves them out.
--
-- When an event or its copy is inserted beside a placement, its key trigger takes the session's
-- advisory lock shared before any row lock (dispatch_lock_event_session, 20261219003933). A
-- placement holds that lock exclusive (dispatch_lock_session_key, 20261219002211), so it either
-- sees an earlier insert and re-keys it or makes the insert wait until it can read the new key.
-- A row lock cannot cover first placement, which inserts the session's own row.
--
-- The triggers fire after a session's row is inserted with a project or its project changes.
--
-- The functions run as their owner (security definer, search_path pinned), so they re-key rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- This makes two functions and two triggers on agent_sessions, under SHARE ROW EXCLUSIVE on it for
-- the catalog write alone; it reads no row, and rewrites and refuses none. The release before places
-- sessions as this one does, and each placement now re-keys the session's events. Rollback is an
-- image rollback; the triggers stay.
create function public.dispatch_rekey_session_subject_events(session text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  key_project text;
  key_owner text;
  key_parties text[];
begin
  select k.project_key, k.owner, k.parties into key_project, key_owner, key_parties
  from public.dispatch_session_owner(session) k;
  update public.events e set subject_project = key_project, subject_owner = key_owner, subject_parties = key_parties
    where public.dispatch_session_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) = session
      and (e.subject_project, e.subject_owner, e.subject_parties) is distinct from (key_project, key_owner, key_parties);
  update public.outbox_role_copy_expiries x set project_key = key_project, owner = key_owner, parties = key_parties
    where x.event_id in (
        select e.id from public.events e
        where public.dispatch_session_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) = session)
      and (x.project_key, x.owner, x.parties) is distinct from (key_project, key_owner, key_parties);
end $$;
revoke execute on function public.dispatch_rekey_session_subject_events(text) from public;
grant execute on function public.dispatch_rekey_session_subject_events(text) to dispatch_app;

create function public.dispatch_rekey_session_events() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  document record;
begin
  for document in
    select a.id, a.subject_project, a.owner, a.parties
    from public.artifacts a
    where a.session_id = to_jsonb(new) ->> tg_argv[0]
  loop
    perform public.dispatch_rekey_document_events(document.id, document.subject_project, document.owner, document.parties);
  end loop;
  perform public.dispatch_rekey_session_subject_events(to_jsonb(new) ->> tg_argv[0]);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_session_events() from public;
grant execute on function public.dispatch_rekey_session_events() to dispatch_app;

create trigger agent_sessions_rekey_events_placed after insert on public.agent_sessions
	for each row when (new.project_key is not null)
	execute function public.dispatch_rekey_session_events('id');
create trigger agent_sessions_rekey_events_moved after update of project_key on public.agent_sessions
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_rekey_session_events('id');
