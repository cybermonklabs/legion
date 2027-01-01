-- 20261231213003_artifacts_person_nodes.up.sql: the trigger on artifacts that keeps the project of
-- person_nodes (20261231213000) right where a document moves to another project.
--
-- No route moves a document. The trigger names the column and runs only where it changes, so every
-- other write of a document pays nothing for it.
--
-- Locks: SHARE ROW EXCLUSIVE on artifacts alone, for this short transaction.
create function public.person_nodes_note_document() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.person_node_notes (kind, id)
  select 'comment', c.id::text from public.comments c where c.artifact_id = new.id;
  return null;
end;
$$;

revoke execute on function public.person_nodes_note_document() from public;

create constraint trigger person_nodes_note_document
  after update of project_key on public.artifacts
  deferrable initially deferred
  for each row
  when (old.project_key is distinct from new.project_key)
  execute function public.person_nodes_note_document();
