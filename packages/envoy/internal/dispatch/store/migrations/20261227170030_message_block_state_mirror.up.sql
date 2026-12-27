-- 20261227170030_message_block_state_mirror.up.sql
--
-- The mirror of message_block_state, the message side of the message_block_state-comment_block_state
-- pair, which is an owed-record pair: owed_at and body_sha256 reach the comment's state row as they
-- stand (mirror_message_block_state_to_comment, 20261227170020), so a moved post's comment owes an
-- index exactly while its message does, and the base's settle of it settles the comment's in the
-- base's transaction. windows_owed_at is not carried, since each side's windows are its own: the
-- function marks the comment owed its windows at its first carry and at each carried index, and the
-- base's settle of the message's windows leaves that mark. A change of body_sha256 is a carried
-- index: it bumps the comment's revision once in the transaction (the revision the transaction's
-- block rows already took, where they came first) and records the body's sum on that revision's
-- comment_block_texts_owed row; a write that changes only the owed marks, as a settle or an index of
-- an unchanged body does, bumps none. next_block is kept one past the highest block number the post
-- holds.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- message_block_state, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function message_block_state_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_block_state_to_comment(old.message_id);
  else
    perform public.mirror_message_block_state_to_comment(new.message_id);
    if tg_op = 'UPDATE' and old.message_id <> new.message_id then
      perform public.mirror_message_block_state_to_comment(old.message_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger message_block_state_mirror after insert or update or delete on message_block_state
  for each row execute function message_block_state_mirror();
