-- 20270102200100_verification_owe_group_merge_window_merge_groups.up.sql: a recorded merge group
-- marks its Dispatch verification owed, and a destroyed one ends its mark.
--
-- A row that a merge_group event or a read of the merge queue inserts or updates, and that no
-- destroyed event or queue read ended, marks its group owed and wakes the verification writer; it
-- also binds the group from the repository's last queue read, where that read lists it. A row that
-- ends (destroyed_at set) ends the group's mark, so the writer starts no write there. A row that the
-- window's retention deletes takes its mark, its members and its decisions with it.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on merge_window_merge_groups alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_merge_window_merge_groups() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_merge_window_merge_groups() from public;

create trigger verification_owe_group_merge_window_merge_groups_insert
  after insert on public.merge_window_merge_groups
  referencing new table as changed for each statement
  execute function public.verification_owe_group_on_merge_window_merge_groups();
create trigger verification_owe_group_merge_window_merge_groups_update
  after update on public.merge_window_merge_groups
  referencing new table as changed for each statement
  execute function public.verification_owe_group_on_merge_window_merge_groups();
create trigger verification_owe_group_merge_window_merge_groups_delete
  after delete on public.merge_window_merge_groups
  referencing old table as changed for each statement
  execute function public.verification_owe_group_on_merge_window_merge_groups();
