-- 20261230200031_comment_block_state_owner.up.sql
--
-- A comment with no issue and no document never owes embedding windows, whichever build writes.
--
-- comment_block_state_owner, a row trigger before a write of windows_owed_at that leaves a mark of
-- owed windows, clears the mark for such a comment, by one probe of comments' primary key. The
-- window arm of either build windows a comment by that mark alone, and the trigger of a comment's
-- write, its index and a rebuild each set it, so such a comment, whose text its conversation alone
-- may read, gets no window and no vector, as 20261230200015 keeps it out of search_items. It comes
-- before any comment of that shape: release 1 writes none until its migrations have run, and the
-- bridge's triggers come after it (20261230200104).
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_block_state, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (pgmigrate.RetryLockTimeouts). The release before this one writes no comment the trigger acts on.
-- Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create function comment_block_state_owner() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if exists (select from public.comments c where c.id = new.comment_id and c.issue_key is null and c.artifact_id is null) then
    new.windows_owed_at := null;
  end if;
  return new;
end;
$$;
revoke execute on function public.comment_block_state_owner() from public;

create trigger comment_block_state_owner before insert or update of windows_owed_at on comment_block_state
  for each row when (new.windows_owed_at is not null)
  execute function comment_block_state_owner();
