-- 20261230095002_access_groups_access_list_changes.up.sql: each statement that writes a group notes a change of the access list
-- before it writes (access_list_note_statement), also one that finds nothing to write.
--
-- Locks: SHARE ROW EXCLUSIVE on access_groups alone, for this short transaction, so a write of it waits and a read does not.
create trigger access_groups_access_list_changes
  before insert or update or delete or truncate on public.access_groups
  for each statement
  execute function public.access_list_note_statement();
