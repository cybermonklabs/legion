-- 20261219003940_events_document_moves.up.sql — a document moved to another owner takes its events
-- and the expiries of their copies with it.
--
-- No route moves a document, but the database admits an update of issues.project_key, which
-- artifacts_issue_project_fkey (20261218184332) cascades to each document of the issue, and
-- artifacts_keys then keys the document by the new project. An event of the document keyed by the
-- old project after that would be one its new project's readers cannot see and its old project's
-- readers can, and the key census would count it. So this trigger re-keys, in the same statement,
-- the document's events and the copy expiries of those events to the document's new key, as
-- artifacts_rekey_children (20261218184400) does for the tables a document owns, on the same WHEN.
-- An issue's move has already locked events and outbox_role_copy_expiries
-- (issues_move_lock_order_events, 20261219003939) before it locked the issue row whose cascade fires
-- this.
--
-- Its function runs as its owner (security definer, search_path pinned), so it re-keys rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Each update writes key columns alone, which no
-- trigger on those tables acts on.
--
-- This makes a function and a trigger. The trigger takes SHARE ROW EXCLUSIVE on artifacts for its
-- catalog write and reads no row. It rewrites and refuses no row, and the release before moves no
-- document. Rollback is an image rollback; the trigger stays.
create function public.dispatch_rekey_artifact_events() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  update public.events set subject_project = new.subject_project, subject_owner = new.owner, subject_parties = new.parties
  where artifact_id = new.id;
  update public.outbox_role_copy_expiries x set project_key = new.subject_project, owner = new.owner, parties = new.parties
  where x.event_id in (select e.id from public.events e where e.artifact_id = new.id);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_artifact_events() from public;
grant execute on function public.dispatch_rekey_artifact_events() to dispatch_app;

create trigger artifacts_rekey_events after update of project_key, session_id, issue_key on public.artifacts
	for each row when ((old.project_key, old.session_id, old.issue_key) is distinct from (new.project_key, new.session_id, new.issue_key))
	execute function public.dispatch_rekey_artifact_events();
