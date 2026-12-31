-- 20261231010301_project_access_access_list_changes.up.sql: each statement that writes an access list notes a change of the access list
-- before it writes (access_list_note_statement), also one that finds nothing to write.
--
-- Locks: SHARE ROW EXCLUSIVE on project_access alone, for this short transaction, so a write of it waits and a read does not.
create trigger project_access_access_list_changes
  before insert or update or delete or truncate on public.project_access
  for each statement
  execute function public.access_list_note_statement();
