-- 20261219003942_events_session_placement.up.sql — a session placed in a project, or tied to a
-- person, after events of it or of its conversation files were written takes those events and the
-- expiries of their copies with it.
--
-- An event of a conversation file takes its file's key (dispatch_document_owner, 20261218184331):
-- the session's project, else owner session:<id> with that session and each person session_owners
-- ties it to. dispatch_rekey_session_documents (20261219002211) re-keys the file and every row it
-- owns when the session is placed or tied, and an event of the file keyed by the key the session had
-- before would be one the file's readers now cannot see and the session's old readers can; the key
-- census counts it. So dispatch_rekey_session_events computes, for each of the session's files, the
-- key dispatch_document_owner answers now, and writes it to the file's events and their copy
-- expiries that hold another (dispatch_rekey_document_events, 20261219003940). It reads no key
-- column of the file, so it holds whichever of the session's triggers fires first.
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
-- An event whose key derives from a session, inserted while the session is placed or tied, must not
-- keep the key the session had: its key trigger reads the session under its snapshot, and the
-- placement's re-key cannot see the uncommitted event. Such an event is a session's own, an event of
-- one of its conversation files, or a references.published event that names one, and the copy
-- expiries of all three. dispatch_lock_session_key, run BEFORE each placement and tie, takes an
-- advisory lock on the session exclusive (pg_advisory_xact_lock on hashtext('dispatch-session-key')
-- and the session's hashtext), which dispatch_lock_event_session (20261219003933) takes shared in
-- each event key trigger before it locks any row or reads the key. So an insert that came first
-- makes the placement wait until it commits, and the placement's re-key then sees the event; a
-- placement that came first makes the insert wait, and the insert then reads the placed session. A
-- row lock `for key share` cannot do this: a first placement inserts the session's row, which no
-- insert of an event could lock beforehand, a tie inserts into session_owners, and a tie re-keys a
-- file's parties alone, a write that `for key share` does not wait on. The lock is the session's
-- alone, so it holds up no write of another session, and only a placement or a tie of that session
-- waits on an insert. The key-fill driver's repair pass (plan ledger H96) is the backstop for a
-- document's or an issue's move alone.
--
-- dispatch_rekey_session_events runs both re-keys. Each trigger's argument names the column of the
-- written row that holds the session's id. The triggers here fire on agent_sessions before (the
-- lock) and after (the re-keys) a session's row is inserted with a project and an update that
-- changes its project, on the WHENs of dispatch_rekey_session_documents' triggers; session_owners'
-- (20261219003943) fire on a tie's insert, in a migration of its own so no migration transaction
-- holds one of the two tables' locks while it waits for the other's.
--
-- The functions run as their owner (security definer, search_path pinned), so they re-key rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- This makes three functions and four triggers on agent_sessions, under SHARE ROW EXCLUSIVE on it for
-- the catalog write alone; it reads no row, and rewrites and refuses none. The release before places
-- sessions as this one does, and each placement now re-keys the session's events. Rollback is an
-- image rollback; the triggers stay.
create function public.dispatch_lock_session_key() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  perform pg_advisory_xact_lock(hashtext('dispatch-session-key'), hashtext(to_jsonb(new) ->> tg_argv[0]));
  return new;
end $$;
revoke execute on function public.dispatch_lock_session_key() from public;
grant execute on function public.dispatch_lock_session_key() to dispatch_app;

create trigger agent_sessions_lock_session_key_placed before insert on public.agent_sessions
	for each row when (new.project_key is not null)
	execute function public.dispatch_lock_session_key('id');
create trigger agent_sessions_lock_session_key_moved before update of project_key on public.agent_sessions
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_lock_session_key('id');

create function public.dispatch_rekey_session_subject_events(session text) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  key_project text;
  key_owner text;
  key_parties text[];
begin
  select k.project_key, k.owner, k.parties into key_project, key_owner, key_parties
  from public.dispatch_session_owner(session) k;
  update public.events e set subject_project = key_project, subject_owner = key_owner, subject_parties = key_parties
    where num_nonnulls(e.project_key, e.issue_key, e.artifact_id) = 0
      and public.dispatch_session_subject_of_event(e.type, e.payload) = session
      and (e.subject_project, e.subject_owner, e.subject_parties) is distinct from (key_project, key_owner, key_parties);
  update public.outbox_role_copy_expiries x set project_key = key_project, owner = key_owner, parties = key_parties
    where x.event_id in (
        select e.id from public.events e
        where num_nonnulls(e.project_key, e.issue_key, e.artifact_id) = 0
          and public.dispatch_session_subject_of_event(e.type, e.payload) = session)
      and (x.project_key, x.owner, x.parties) is distinct from (key_project, key_owner, key_parties);
end $$;
revoke execute on function public.dispatch_rekey_session_subject_events(text) from public;
grant execute on function public.dispatch_rekey_session_subject_events(text) to dispatch_app;

create function public.dispatch_rekey_session_events() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  document record;
begin
  for document in
    select a.id, k.project_key, k.owner, k.parties
    from public.artifacts a
    cross join lateral public.dispatch_document_owner(a.project_key, a.session_id) k
    where a.session_id = to_jsonb(new) ->> tg_argv[0]
  loop
    perform public.dispatch_rekey_document_events(document.id, document.project_key, document.owner, document.parties);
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
