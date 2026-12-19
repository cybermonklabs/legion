-- 20261219002211_session_rekey_documents.up.sql — a session placed in a project, or tied to a
-- person, after its conversation files were written takes those files and every row they own with
-- it.
--
-- A conversation file's key is its session's (dispatch_document_owner, 20261218184331): the
-- session's project, else owner session:<id> with that session and each person session_owners ties
-- it to as its parties. A file written before its session was placed in a project
-- (agent_sessions.project_key, which a proven token's request or the key fill writes) or before
-- session_owners tied the session to a person holds the key the session had then, and so does each
-- row it owns and the target of each reference that names it. A reader of the old key would see the
-- file as its session's alone where its project's members now read it, and the key census counts it.
--
-- So dispatch_rekey_session_documents, for each conversation file of the session whose key is not
-- the one dispatch_document_owner answers now, writes that key to the file, to every row it owns
-- (dispatch_rekey_document_rows, 20261218184400) and to the target of every reference that names it
-- (dispatch_reread_document_citations, 20261219002210), whose project dispatch_project_of_item
-- reads through the session; after a tie the target is as it was, and the re-read writes no row.
-- Once every such file is re-keyed, it writes project_key again, as
-- dispatch_project_of_suggestion_source answers it now, on each write suggestion whose source is
-- one of those files (an ask on it; write_suggestions' source_artifact_id), in one statement that
-- reads those rows through main's write_suggestions_source_artifact_id (20261125120103), not the
-- whole table (store.TestThePlacementsSuggestionUpdateReadsTheSourceIndex). A file or row the key
-- fill has not reached yet it writes too, for the reason
-- dispatch_rekey_document_rows gives: a fill batch open across the placement would otherwise write
-- the old key. Its argument names the column of the written row that holds the session's id.
-- It fires after a session's row is inserted with a project and after an update that changes its
-- project, by the triggers here, and after a tie's insert, by session_owners_rekey_documents
-- (20261219002212), in a migration of its own so no migration transaction holds one of the two
-- tables' locks while it waits for the other's. Nothing removes a tie or a placement. It writes the
-- file's key columns alone, which neither artifacts_keys nor artifacts_rekey_children (each `update
-- of project_key, session_id, issue_key`) acts on.
--
-- dispatch_lock_session_key takes the advisory lock on the session exclusive
-- (pg_advisory_xact_lock on hashtext('dispatch-session-key') and the session's hashtext), before a
-- placement's row is written, by agent_sessions_lock_session_key_placed and _moved here, and before
-- a tie's, by session_owners_lock_session_key (20261219002212). Every key trigger that reads a
-- session's key takes the same lock shared first (dispatch_share_session_key, 20261218184331), so a
-- file or row inserted beside a placement or tie either commits before it, and the re-key above
-- sees it, or waits for it and reads the new key. Without it, such a row could commit the session's
-- old key, session:<id>, which every full member reads, after the session was placed into a
-- private project.
--
-- The functions run as their owner (security definer, search_path pinned), so they re-key rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- This makes two functions and four triggers on agent_sessions, under SHARE ROW EXCLUSIVE on it for
-- the catalog write alone; it reads no row, and rewrites and refuses none. The release before
-- places sessions as this one does, and each placement now takes the lock and re-keys the files.
-- Rollback is an image rollback; the triggers stay.
create function public.dispatch_lock_session_key() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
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

create function public.dispatch_rekey_session_documents() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  document record;
  rekeyed uuid[] := '{}';
begin
  for document in
    select a.id, a.ref_key, k.project_key, k.owner, k.parties
    from public.artifacts a
    cross join lateral public.dispatch_document_owner(a.project_key, a.session_id) k
    where a.session_id = to_jsonb(new) ->> tg_argv[0]
      and (a.subject_project, a.owner, a.parties) is distinct from (k.project_key, k.owner, k.parties)
  loop
    update public.artifacts set subject_project = document.project_key, owner = document.owner, parties = document.parties
    where id = document.id;
    perform public.dispatch_rekey_document_rows(document.id, document.project_key, document.owner, document.parties);
    perform public.dispatch_reread_document_citations(document.ref_key, document.id);
    rekeyed := rekeyed || document.id;
  end loop;
  if cardinality(rekeyed) > 0 then
    update public.write_suggestions w
    set project_key = public.dispatch_project_of_suggestion_source(w.source_issue_key, w.source_artifact_id, w.source_ask_id)
    where w.source_artifact_id = any(rekeyed)
      and w.project_key is distinct from public.dispatch_project_of_suggestion_source(
        w.source_issue_key, w.source_artifact_id, w.source_ask_id);
  end if;
  return null;
end $$;
revoke execute on function public.dispatch_rekey_session_documents() from public;
grant execute on function public.dispatch_rekey_session_documents() to dispatch_app;

create trigger agent_sessions_rekey_documents_placed after insert on public.agent_sessions
	for each row when (new.project_key is not null)
	execute function public.dispatch_rekey_session_documents('id');
create trigger agent_sessions_rekey_documents_moved after update of project_key on public.agent_sessions
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_rekey_session_documents('id');
