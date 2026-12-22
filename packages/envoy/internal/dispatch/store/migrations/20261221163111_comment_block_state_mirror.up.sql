-- 20261221163111_comment_block_state_mirror.up.sql
--
-- The mirror of comment_block_state, the comment side of the message_block_state-comment_block_state
-- owed-record pair: a moved post's owed_at, windows_owed_at and body_sha256 reach its message's state
-- row as they stand (mirror_comment_block_state_to_message, 20261221163100), so release 1's drain of
-- the comment's index or windows settles the message's twin in the drain's transaction, and the
-- base's drain finds nothing left to index. revision and next_block have no message side.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_block_state, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the trigger writes nothing for its writes until the copy carries a post, and
-- that release serves on this schema; rolling back past it is its .down.sql.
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
