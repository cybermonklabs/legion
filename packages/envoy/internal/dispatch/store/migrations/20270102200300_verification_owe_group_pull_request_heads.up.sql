-- 20270102200300_verification_owe_group_pull_request_heads.up.sql: a change of a pull request that
-- can change a live merge group's answer marks the group owed.
--
-- A group commit merges each member at the head the merge queue listed it at
-- (verification_group_members), and a member passes only where every pull request that decides the
-- run at that head passes. So where Dispatch first stores a pull request, stores a new head for it,
-- deletes it, or changes a fact of it that decides which issue owns it or whether it decides at its
-- head (the columns the writer's own trigger on this table watches), each live group is marked owed
-- that holds the pull request, or that holds a member queued at the pull request's old or new head.
-- The writer then decides the group again: it fails a member whose head moved, and judges each
-- member by the pull requests that decide at its head now.
--
-- A first head row or a new head also binds each group of the repository's stored queue read that
-- waited for Dispatch to store the head the read listed (verification_bind_stored_groups).
--
-- The trigger runs when its transaction commits, and first tries the repository's binding lock
-- (verification_group_lock). Where it holds it, it sees each binding that a transaction which held
-- the lock before committed, and a binding after it sees this row. Where another transaction holds
-- it, every live group of the repository is marked instead.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on pull_request_heads alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_pull_request_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  repository text := coalesce(new.repo, old.repo);
  grouped record;
begin
  if not public.verification_group_lock(repository) then
    return null;
  end if;
  if tg_op = 'INSERT' or (tg_op = 'UPDATE' and old.head_sha is distinct from new.head_sha) then
    perform public.verification_bind_stored_groups(repository);
  end if;
  for grouped in
    select b.repo, array_agg(distinct b.head_sha) as heads from public.verification_group_members b
      join public.merge_window_merge_groups g on g.repo = b.repo and g.head_sha = b.head_sha and g.destroyed_at is null
     where lower(b.repo) = lower(repository)
       and (b.number in (new.number, old.number) or b.member_head in (new.head_sha, old.head_sha))
     group by b.repo
  loop
    perform public.verification_owe_group(grouped.repo, grouped.heads);
  end loop;
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_pull_request_heads() from public;

create constraint trigger verification_owe_group_pull_request_heads_insert
  after insert on public.pull_request_heads
  deferrable initially deferred for each row
  execute function public.verification_owe_group_on_pull_request_heads();
create constraint trigger verification_owe_group_pull_request_heads_update
  after update on public.pull_request_heads
  deferrable initially deferred for each row
  when ((old.repo, old.number, old.head_sha, old.base_ref, old.state, old.issue_key, old.head_ref, old.read_via)
    is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.issue_key, new.head_ref, new.read_via)
    or (old.event_at, old.checked_at, old.verified_head_repository, old.verified_repository_head_sha,
      old.verified_repository_event_at)
    is distinct from (new.event_at, new.checked_at, new.verified_head_repository, new.verified_repository_head_sha,
      new.verified_repository_event_at))
  execute function public.verification_owe_group_on_pull_request_heads();
create constraint trigger verification_owe_group_pull_request_heads_delete
  after delete on public.pull_request_heads
  deferrable initially deferred for each row
  execute function public.verification_owe_group_on_pull_request_heads();
