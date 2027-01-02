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
-- A first head row, a new head or a deleted row also marks the repository for the writer to bind
-- each group of its stored queue read that waited for Dispatch to store the head the read listed
-- (verification_owe_group_bind): a read binds a member only at the head Dispatch stores, or at the
-- listed head where Dispatch stores none. The repository's mark names no group, so it holds for a
-- queue read or a group that a transaction open at the same time writes, and the writer binds from
-- the rows it finds stored once this transaction commits.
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
  if tg_op <> 'UPDATE' or old.head_sha is distinct from new.head_sha or lower(old.repo) <> lower(new.repo) then
    perform public.verification_owe_group_bind(repository);
    if tg_op = 'UPDATE' and lower(old.repo) <> lower(new.repo) then
      perform public.verification_owe_group_bind(old.repo);
    end if;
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

create trigger verification_owe_group_pull_request_heads_insert
  after insert on public.pull_request_heads
  for each row
  execute function public.verification_owe_group_on_pull_request_heads();
create trigger verification_owe_group_pull_request_heads_update
  after update on public.pull_request_heads
  for each row
  when ((old.repo, old.number, old.head_sha, old.base_ref, old.state, old.issue_key, old.head_ref, old.read_via)
    is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.issue_key, new.head_ref, new.read_via)
    or (old.event_at, old.checked_at, old.verified_head_repository, old.verified_repository_head_sha,
      old.verified_repository_event_at)
    is distinct from (new.event_at, new.checked_at, new.verified_head_repository, new.verified_repository_head_sha,
      new.verified_repository_event_at))
  execute function public.verification_owe_group_on_pull_request_heads();
create trigger verification_owe_group_pull_request_heads_delete
  after delete on public.pull_request_heads
  for each row
  execute function public.verification_owe_group_on_pull_request_heads();
