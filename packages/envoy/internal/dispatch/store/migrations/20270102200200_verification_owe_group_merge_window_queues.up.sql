-- 20270102200200_verification_owe_group_merge_window_queues.up.sql: a read of the merge queue that
-- changes what the window records of it binds the groups it lists and marks each live group owed.
--
-- The window stores its last complete read of a repository's merge queue in merge_window_queues, in
-- queue order. Where a stored read differs from the one before, each live group that it lists and
-- that no read bound yet is bound to its members, and every live group of the repository is marked
-- owed, since a member can have left or joined the queue before it. A read equal to the last one
-- changes nothing and marks nothing.
--
-- The trigger runs when its transaction commits, and binds from the read stored then
-- (verification_bind_stored_groups). A transaction that stores a head the read lists, open at the
-- same time, binds from this read if it commits after it, and this read binds from that head if it
-- commits after.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on merge_window_queues alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_merge_window_queues() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.verification_bind_stored_groups(new.repo);
  perform public.verification_owe_group(new.repo, null);
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_merge_window_queues() from public;

create constraint trigger verification_owe_group_merge_window_queues_insert
  after insert on public.merge_window_queues
  deferrable initially deferred for each row
  execute function public.verification_owe_group_on_merge_window_queues();
create constraint trigger verification_owe_group_merge_window_queues_update
  after update of entries on public.merge_window_queues
  deferrable initially deferred for each row when (old.entries is distinct from new.entries)
  execute function public.verification_owe_group_on_merge_window_queues();
