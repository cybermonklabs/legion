-- 20261229063003_artifacts_person_answers.up.sql: the trigger on artifacts that keeps the owners of
-- person_answers (20261229063000) right where a document moves to another issue or project.
--
-- No route moves a document. The trigger names the two columns and runs only where one changes, so
-- every other write of a document pays nothing for it.
--
-- Locks: SHARE ROW EXCLUSIVE on artifacts alone, for this short transaction.
create function public.person_answers_document_moved() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  update public.person_answers kept
  set document_issue_key = new.issue_key, project_key = new.project_key
  from public.asks a
  where a.artifact_id = new.id and kept.ask_id = a.id;
  return null;
end;
$$;

revoke execute on function public.person_answers_document_moved() from public;

create trigger person_answers_document_moved
  after update of issue_key, project_key on public.artifacts
  for each row
  when (old.issue_key is distinct from new.issue_key or old.project_key is distinct from new.project_key)
  execute function public.person_answers_document_moved();
