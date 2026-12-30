-- 20261230095004_projects_access_list_changes.up.sql: each statement that names a project's owner notes a change of the access list
-- before it writes (access_list_note_statement), also one that finds nothing to write.
--
-- Locks: SHARE ROW EXCLUSIVE on projects alone, for this short transaction, so a write of it waits and a read does not.
create trigger projects_access_list_changes
  before update of owner on public.projects
  for each statement
  execute function public.access_list_note_statement();
