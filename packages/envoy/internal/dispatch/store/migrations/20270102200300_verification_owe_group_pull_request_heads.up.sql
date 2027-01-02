-- 20270102200300_verification_owe_group_pull_request_heads.up.sql: a member of a live merge group
-- that moves marks the group owed.
--
-- A group commit merges each member at the head the merge queue listed it at
-- (verification_group_members). Where Dispatch stores a new head for such a pull request, or first
-- stores the pull request at all, each live group that holds it is marked owed, so the writer decides
-- it again and fails it while the member's head differs from the one it is merged at. It also binds
-- each group of the repository's last queue read that waited for Dispatch to store the head the read
-- listed (verification_bind_groups).
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_pull_request_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  grouped record;
begin
  perform public.verification_bind_groups(q.repo, q.entries) from public.merge_window_queues q where lower(q.repo) = lower(new.repo);
  for grouped in
    select b.repo, array_agg(b.head_sha) as heads from public.verification_group_members b
      join public.merge_window_merge_groups g on g.repo = b.repo and g.head_sha = b.head_sha and g.destroyed_at is null
     where lower(b.repo) = lower(new.repo) and b.number = new.number
     group by b.repo
  loop
    perform public.verification_owe_group(grouped.repo, grouped.heads);
  end loop;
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
