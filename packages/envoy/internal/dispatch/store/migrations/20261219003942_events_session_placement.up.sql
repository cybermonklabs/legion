-- 20261219003942_events_session_placement.up.sql — a session placed in a project, or tied to a
-- person, after events of its conversation files were written takes those events and the expiries
-- of their copies with it.
--
-- An event of a conversation file takes its file's key (dispatch_document_owner, 20261218184331):
-- the session's project, else owner session:<id> with that session and each person session_owners
-- ties it to. 4k re-keys the file and every row it owns when the session is placed or tied
-- (dispatch_rekey_session_documents, 20261219002211), and an event of the file keyed by the key the
-- session had before would be one the file's readers now cannot see and the session's old readers
-- can; the key census counts it. So dispatch_rekey_session_events writes, to each event of each of
-- the session's files whose key is not the one dispatch_document_owner answers now, that key, and
-- the same to the copy expiries of those events. Its argument names the column of the written row
-- that holds the session's id. The triggers here fire after a session's row is inserted with a
-- project and after an update that changes its project, on 4k's WHENs, and after the file's
-- re-key, since their names sort after 4k's; session_owners_rekey_events (20261219003943) fires it
-- after a tie's insert, in a migration of its own so no migration transaction holds one of the two
-- tables' locks while it waits for the other's. Each update writes key columns alone, which no
-- trigger on those tables acts on.
--
-- The function runs as its owner (security definer, search_path pinned), so it re-keys rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- This makes a function and two triggers on agent_sessions, under SHARE ROW EXCLUSIVE on it for the
-- catalog write alone; it reads no row, and rewrites and refuses none. The release before places
-- sessions as this one does, and each placement now re-keys the files' events. Rollback is an image
-- rollback; the triggers stay.
create function public.dispatch_rekey_session_events() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  update public.events e set subject_project = k.project_key, subject_owner = k.owner, subject_parties = k.parties
  from public.artifacts a
  cross join lateral public.dispatch_document_owner(a.project_key, a.session_id) k
  where a.session_id = to_jsonb(new) ->> tg_argv[0]
    and e.artifact_id = a.id
    and (e.subject_project, e.subject_owner, e.subject_parties) is distinct from (k.project_key, k.owner, k.parties);
  update public.outbox_role_copy_expiries x set project_key = k.project_key, owner = k.owner, parties = k.parties
  from public.events e
  join public.artifacts a on a.id = e.artifact_id
  cross join lateral public.dispatch_document_owner(a.project_key, a.session_id) k
  where a.session_id = to_jsonb(new) ->> tg_argv[0]
    and x.event_id = e.id
    and (x.project_key, x.owner, x.parties) is distinct from (k.project_key, k.owner, k.parties);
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
