-- 20261218184401_issue_moves_rekey_block_ref_targets.up.sql — the target key of a block reference
-- that names an issue or one of its items follows the issue: its move, and its creation after the
-- reference.
--
-- block_refs.target_project_key is the project of the item a reference names
-- (dispatch_project_of_item, read when its key trigger fires), and an issue's items take its
-- project: its documents through artifacts_issue_project_fkey's cascade, and its blocks, asks,
-- comments, messages and check results through their issue. So a move leaves every reference to
-- the issue or to an item of it holding the old project as its target, which the reader would
-- check against the old project. Every such reference held the old project before the move, so
-- this trigger reads the references whose target is the moved issue's old project, and writes the
-- target again where dispatch_project_of_item now answers another. block_refs holds no index on
-- target_project_key, so the read walks the table; no route moves an issue, and a move by hand
-- pays that walk once.
--
-- A reference may also name an issue before the issue exists: text.TargetID reads an issue's key
-- from the citation's text alone, so refs stores a citation of PUB-120 before PUB-120 is made, and
-- its key trigger stores a null target, since dispatch_project_of_item finds no issue. So
-- issues_reread_block_ref_targets, after each issue's insert, writes the new issue's project as the
-- target of every reference that names its key and holds another, read through block_refs_to, and
-- as the target_project_key of every write suggestion that names it (write_suggestions'
-- target_project_key, slice 2k's, which its census compares with dispatch_project_of_item and
-- nothing else re-reads), read through write_suggestions_suggested (20261219002216). Its other
-- items (asks, comments, messages, results) are named by ids made with them, which no citation
-- holds before they exist; their targets are the key slices' that key those kinds. It first takes
-- the issue's name lock exclusive (dispatch_lock_item_names on issue:<key>, 20261218184331), which
-- every citation's key trigger takes shared before it reads its target: a citation written beside
-- the insert either commits first, and the update here sees it, or waits and reads the new issue.
--
-- Both fire after the issue's row is written; the move's fires where project_key changes (its
-- WHEN), and after the foreign keys' cascades, whose triggers sort before it, so
-- dispatch_project_of_item reads the moved documents. Their functions run as their owner (security
-- definer, search_path pinned), so they re-key rows the writer's policy would not show, and
-- EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Each update writes target_project_key alone,
-- which no key trigger (block_refs' `update of artifact_id, to_kind, to_id`, write_suggestions'
-- `update of source_issue_key, source_artifact_id, source_ask_id, suggested_kind, suggested_id`)
-- and no audited trigger acts on.
--
-- This makes two functions and two triggers. Each trigger takes SHARE ROW EXCLUSIVE on issues,
-- which holds off writes of an issue and no read, for the catalog write alone, and reads no row. It
-- rewrites and refuses no row; the release before moves no issue, and an issue it makes re-reads
-- the references that name it. Rollback is an image rollback; the triggers stay.
create function public.dispatch_rekey_issue_block_ref_targets() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.target_project_key = old.project_key
    and public.dispatch_project_of_item(b.to_kind, b.to_id) is distinct from old.project_key;
  return null;
end $$;
revoke execute on function public.dispatch_rekey_issue_block_ref_targets() from public;
grant execute on function public.dispatch_rekey_issue_block_ref_targets() to dispatch_app;

create trigger issues_rekey_block_ref_targets after update of project_key on public.issues
	for each row when (old.project_key is distinct from new.project_key)
	execute function public.dispatch_rekey_issue_block_ref_targets();

create function public.dispatch_reread_issue_citations() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_lock_item_names(array['issue'], array[new.key]);
  update public.block_refs b set target_project_key = new.project_key
  where b.to_kind = 'issue' and b.to_id = new.key and b.target_project_key is distinct from new.project_key;
  update public.write_suggestions w set target_project_key = new.project_key
  where w.suggested_kind = 'issue' and w.suggested_id = new.key and w.target_project_key is distinct from new.project_key;
  return null;
end $$;
revoke execute on function public.dispatch_reread_issue_citations() from public;
grant execute on function public.dispatch_reread_issue_citations() to dispatch_app;

create trigger issues_reread_block_ref_targets after insert on public.issues
	for each row execute function public.dispatch_reread_issue_citations();
