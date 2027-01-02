-- 20270102200200_verification_owe_group_merge_window_queues.up.sql: a read of the merge queue that
-- changes what the window records of it asks the writer to bind its groups and marks each live
-- group owed.
--
-- The window stores its last complete read of a repository's merge queue in merge_window_queues, in
-- queue order. Where a stored read differs from the one before, the repository is marked for the
-- writer to bind each live group that the read lists and that no read bound yet
-- (verification_owe_group_bind), and every live group of the repository is marked owed, since a
-- member can have left or joined the queue before it. A read equal to the last one changes nothing
-- and marks nothing.
--
-- The repository's mark names no group, so it holds for a group that the window records in a
-- transaction open at the same time. The writer binds from the read it finds stored once this
-- transaction commits (verification_bind_stored_groups).
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on merge_window_queues alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_merge_window_queues() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.verification_owe_group_bind(new.repo);
  perform public.verification_owe_group(new.repo, null);
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_merge_window_queues() from public;

create trigger verification_owe_group_merge_window_queues_insert
  after insert on public.merge_window_queues
  for each row execute function public.verification_owe_group_on_merge_window_queues();
create trigger verification_owe_group_merge_window_queues_update
  after update of entries on public.merge_window_queues
  for each row when (old.entries is distinct from new.entries)
  execute function public.verification_owe_group_on_merge_window_queues();
