-- 20261219003940_events_document_moves.up.sql — a document moved to another owner takes its events
-- and the expiries of their copies with it.
--
-- No route moves a document, but the database admits an update of issues.project_key, which
-- artifacts_issue_project_fkey (20261218184332) cascades to each document of the issue, and
-- artifacts_keys then keys the document by the new project. An event of the document keyed by the
-- old project after that would be one its new project's readers cannot see and its old project's
-- readers can, and the key census would count it. So dispatch_rekey_document_events writes a
-- document's key to its events and to the copy expiries of those events where they hold another,
-- as dispatch_rekey_document_rows (20261218184400) does for the tables a document owns, and
-- artifacts_rekey_events calls it with the moved document's new key, on artifacts_rekey_children's
-- WHEN; dispatch_rekey_session_events (20261219003942) calls it for a session's conversation files.
-- A document's events are the events whose artifact_id names it and the references.published
-- events of no owner whose payload names it, whose subject dispatch_subject_of_event takes from the
-- document too; events_references_document (20261219003945) indexes the second.
-- It re-keys a row that holds no key yet too: a key fill batch computes such a row's key from its
-- statement's snapshot, so a placement that skipped the row and committed inside that window would
-- leave the fill to write the old key, where a re-key that writes or waits on the row makes the
-- fill's `is null` re-check skip it (store.TestADocumentReKeyThatWaitsOnTheFillTakesTheFileEvent). An
-- issue's move has already locked events and outbox_role_copy_expiries (issues_move_lock_order_events,
-- 20261219003939) before it locked the issue row whose cascade fires this.
--
-- Both functions run as their owner (security definer, search_path pinned), so they re-key rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Each update writes key columns alone, which no
-- trigger on those tables acts on.
--
-- This makes two functions and a trigger. The trigger takes SHARE ROW EXCLUSIVE on artifacts for its
-- catalog write and reads no row. It rewrites and refuses no row, and the release before moves no
-- document. Rollback is an image rollback; the trigger stays.
create function public.dispatch_rekey_document_events(document uuid, key_project text, key_owner text, key_parties text[])
returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  update public.events set subject_project = key_project, subject_owner = key_owner, subject_parties = key_parties
    where artifact_id = document
      and (subject_project, subject_owner, subject_parties) is distinct from (key_project, key_owner, key_parties);
  update public.outbox_role_copy_expiries x set project_key = key_project, owner = key_owner, parties = key_parties
    where x.event_id in (select e.id from public.events e where e.artifact_id = document)
      and (x.project_key, x.owner, x.parties) is distinct from (key_project, key_owner, key_parties);
  update public.events set subject_project = key_project, subject_owner = key_owner, subject_parties = key_parties
    where type = 'references.published' and num_nonnulls(project_key, issue_key, artifact_id) = 0
      and payload ->> 'artifact_id' = document::text
      and (subject_project, subject_owner, subject_parties) is distinct from (key_project, key_owner, key_parties);
  update public.outbox_role_copy_expiries x set project_key = key_project, owner = key_owner, parties = key_parties
    where x.event_id in (
        select e.id from public.events e
        where e.type = 'references.published' and num_nonnulls(e.project_key, e.issue_key, e.artifact_id) = 0
          and e.payload ->> 'artifact_id' = document::text)
      and (x.project_key, x.owner, x.parties) is distinct from (key_project, key_owner, key_parties);
end $$;
revoke execute on function public.dispatch_rekey_document_events(uuid, text, text, text[]) from public;
grant execute on function public.dispatch_rekey_document_events(uuid, text, text, text[]) to dispatch_app;

create function public.dispatch_rekey_artifact_events() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  perform public.dispatch_rekey_document_events(new.id, new.subject_project, new.owner, new.parties);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_artifact_events() from public;
grant execute on function public.dispatch_rekey_artifact_events() to dispatch_app;

create trigger artifacts_rekey_events after update of project_key, session_id, issue_key on public.artifacts
	for each row when ((old.project_key, old.session_id, old.issue_key) is distinct from (new.project_key, new.session_id, new.issue_key))
	execute function public.dispatch_rekey_artifact_events();
