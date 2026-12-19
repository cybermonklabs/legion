-- 20261219002218_projects_reread_component_citations.up.sql — the target key of a block reference
-- that names a component follows its project's creation after the reference.
--
-- A component is cited as <KEY>/component/<id>, which text.TargetID reads from the citation's text
-- alone, and dispatch_project_of_item answers its project from projects alone, the part of the id
-- before the first `/` (20261217062945). So refs stores a citation of NEW/component/api before
-- project NEW exists, and block_refs' key trigger stores a null target; once NEW is made, the key
-- census compares that null with NEW for ever, and the fill, which writes only rows whose key and
-- owner are both null, cannot mend it. No key slice keys components (its project_key is main's,
-- which flip slice 2 holds), and block_refs is the first table that holds such a citation, so this
-- slice owns the re-read (plan ledger H94).
--
-- dispatch_reread_project_citations, after each project's insert, takes the project's name lock
-- exclusive (dispatch_lock_item_names on project:<KEY>, 20261218184331), which every citation's
-- key trigger takes shared, by dispatch_item_name, before it reads its target, and then writes the
-- new key as the target of every reference of kind component whose id names it and holds
-- another, read through block_refs_to on to_kind. A citation written beside the insert either
-- commits first, and the update sees it, or waits and reads the new project. A write suggestion
-- names a committed item (api.persistSuggestions), so none names a component of a project not yet
-- made, and this reads no suggestion.
--
-- The function runs as its owner (security definer, search_path pinned), so it re-keys rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Its update writes target_project_key alone,
-- which no key trigger (block_refs' `update of artifact_id, to_kind, to_id`) and no audited
-- trigger acts on.
--
-- This makes a function and a trigger. The trigger takes SHARE ROW EXCLUSIVE on projects, which
-- holds off writes of a project and no read, for the catalog write alone, and reads no row. It
-- rewrites and refuses no row; a project the release before makes re-reads the references that
-- name it. Rollback is an image rollback; the trigger stays.
create function public.dispatch_reread_project_citations() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_lock_item_names(array['project'], array[new.key]);
  update public.block_refs b set target_project_key = new.key
  where b.to_kind = 'component' and split_part(b.to_id, '/', 1) = new.key
    and b.target_project_key is distinct from new.key;
  return null;
end $$;
revoke execute on function public.dispatch_reread_project_citations() from public;
grant execute on function public.dispatch_reread_project_citations() to dispatch_app;

create trigger projects_reread_component_citations after insert on public.projects
	for each row execute function public.dispatch_reread_project_citations();
