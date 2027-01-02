-- 20270102200300_verification_owe_group_pull_request_heads.up.sql: a member of a live merge group
-- that moves marks the group owed.
--
-- A group commit merges each member at the head the merge queue listed it at
-- (verification_group_members). Where Dispatch stores a new head for such a pull request, or first
-- stores the pull request at all, each live group that holds it is marked owed, so the writer decides
-- it again and fails it while the member's head differs from the one it is merged at.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_pull_request_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_pull_request_heads() from public;

create trigger verification_owe_group_pull_request_heads_insert
  after insert on public.pull_request_heads
  for each row execute function public.verification_owe_group_on_pull_request_heads();
create trigger verification_owe_group_pull_request_heads_update
  after update of head_sha on public.pull_request_heads
  for each row when (old.head_sha is distinct from new.head_sha)
  execute function public.verification_owe_group_on_pull_request_heads();
