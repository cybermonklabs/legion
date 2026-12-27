-- 20261227170031_comment_block_state_mirror.up.sql
--
-- The mirror of comment_block_state, the comment side of the message_block_state-comment_block_state
-- owed-record pair: a moved post's owed_at and body_sha256 reach its message's state row as they
-- stand (mirror_comment_block_state_to_message, 20261227170020), so release 1's drain of the
-- comment's index settles the message's twin in the drain's transaction, and the base's drain finds
-- nothing left to index. windows_owed_at is not carried, since each side's windows are its own: the
-- function marks the message owed its windows at its first carry and at each carried change of its
-- body. revision and next_block have no message side.
--
-- comment_block_state_owner, a BEFORE INSERT OR UPDATE row trigger on a write that leaves a mark of
-- owed windows, clears the mark for a comment with no issue and no document, by one probe of
-- comments' primary key. The window arm of either build windows a comment by that mark alone, and
-- the trigger of a comment's write, its index and a rebuild each set it, so such a comment, whose
-- text its conversation alone may read, gets no window and no vector whichever build runs, as
-- 20261227170015 keeps it out of search_items. It comes before any comment of that shape: release 1
-- writes none until its migrations have run, and the mirror none before the arm.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_block_state, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the mirror trigger writes nothing for its writes until the copy carries a
-- post, and that release serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function comment_block_state_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_block_state_to_message(old.comment_id);
  else
    perform public.mirror_comment_block_state_to_message(new.comment_id);
    if tg_op = 'UPDATE' and old.comment_id <> new.comment_id then
      perform public.mirror_comment_block_state_to_message(old.comment_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comment_block_state_mirror after insert or update or delete on comment_block_state
  for each row execute function comment_block_state_mirror();

create function comment_block_state_owner() returns trigger language plpgsql as $$
begin
  if exists (select from public.comments c where c.id = new.comment_id and c.issue_key is null and c.artifact_id is null) then
    new.windows_owed_at := null;
  end if;
  return new;
end;
$$;

create trigger comment_block_state_owner before insert or update on comment_block_state
  for each row when (new.windows_owed_at is not null)
  execute function comment_block_state_owner();
