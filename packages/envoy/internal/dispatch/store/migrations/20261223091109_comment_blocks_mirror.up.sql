-- 20261223091109_comment_blocks_mirror.up.sql
--
-- The mirror of comment_blocks, the comment side of the message_blocks-comment_blocks pair: each
-- block a comment index writes, moves or removes on a moved post reaches the message's block of the
-- same id (mirror_comment_block_to_message, 20261223091100), its node as the message's, and its
-- made_at as coalesce(made_at, changed_at), since a comment index of an edited post writes made_at
-- null where message_blocks.made_at is not null. changed_revision has no message side.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_blocks, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the trigger writes nothing for its writes until the copy carries a post, and
-- that release serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function comment_blocks_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_block_to_message(old.comment_id, old.block_id);
  else
    perform public.mirror_comment_block_to_message(new.comment_id, new.block_id);
    if tg_op = 'UPDATE' and (old.comment_id, old.block_id) <> (new.comment_id, new.block_id) then
      perform public.mirror_comment_block_to_message(old.comment_id, old.block_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comment_blocks_mirror after insert or update or delete on comment_blocks
  for each row execute function comment_blocks_mirror();
