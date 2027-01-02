-- 20270102200100_verification_owe_group_merge_window_merge_groups.up.sql: a recorded merge group
-- marks its Dispatch verification owed.
--
-- A row that a merge_group event or a read of the merge queue inserts or updates, and that no
-- destroyed event or queue read ended, marks its group owed and wakes the verification writer. The
-- writer binds the repository of each mark it reads from its stored queue read, so the mark also
-- asks for the group's binding, where that read lists it. A row that ends (destroyed_at set) marks
-- nothing, and the writer ends the marks it finds of a group that is not live, with no write. So no
-- trigger changes or deletes a mark, and none waits for a row the writer holds. A row that the
-- window's retention deletes takes its members and decisions with it.
--
-- While the window records a group live, the ordinary writer leaves its commit to the group. So a
-- group that ends or is deleted marks the issue of each open pull request at its commit
-- (verification_owe_head), and the writer decides that pull request's own run there.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on merge_window_merge_groups alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_merge_window_merge_groups() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  repository text;
begin
  if tg_op = 'DELETE' then
    delete from public.verification_group_members b using changed c where b.repo = c.repo and b.head_sha = c.head_sha;
    delete from public.verification_group_decisions d using changed c where d.repo = c.repo and d.head_sha = c.head_sha;
    perform public.verification_owe_head(c.repo, c.head_sha) from changed c where c.destroyed_at is null;
    return null;
  end if;
  if tg_op = 'UPDATE' then
    perform public.verification_owe_head(c.repo, c.head_sha)
      from changed c join before b on b.repo = c.repo and b.head_sha = c.head_sha
     where c.destroyed_at is not null and b.destroyed_at is null;
  end if;
  for repository in select distinct c.repo from changed c where c.destroyed_at is null loop
    perform public.verification_owe_group(repository, array(select c.head_sha from changed c where c.repo = repository and c.destroyed_at is null));
  end loop;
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
  referencing old table as before new table as changed for each statement
  execute function public.verification_owe_group_on_merge_window_merge_groups();
create trigger verification_owe_group_merge_window_merge_groups_delete
  after delete on public.merge_window_merge_groups
  referencing old table as changed for each statement
  execute function public.verification_owe_group_on_merge_window_merge_groups();
