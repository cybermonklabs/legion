-- 20261223091113_comment_block_refs_mirror.up.sql
--
-- The mirror of comment_block_refs, the comment side of the message_block_refs-comment_block_refs
-- pair: each block mention a comment index writes or deletes on a moved post reaches the message's
-- of the same block, target and kind (mirror_comment_block_ref_to_message, 20261223091100), its
-- from_node as the message's node. The message side's statement triggers, which owe the forms
-- queues, return under the mirroring guard (20261223091101), and the queue pairs carry the comment
-- side's own record. A post with no issue keeps its block mentions on the comment side alone: the
-- base's index of a message with no issue records none, and would delete any it found.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_block_refs, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the trigger writes nothing for its writes until the copy carries a post, and
-- that release serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function comment_block_refs_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_block_ref_to_message(old.comment_id, old.block_id, old.to_kind, old.to_id, old.kind);
  else
    perform public.mirror_comment_block_ref_to_message(new.comment_id, new.block_id, new.to_kind, new.to_id, new.kind);
    if tg_op = 'UPDATE' and (old.comment_id, old.block_id, old.to_kind, old.to_id, old.kind)
                         <> (new.comment_id, new.block_id, new.to_kind, new.to_id, new.kind) then
      perform public.mirror_comment_block_ref_to_message(old.comment_id, old.block_id, old.to_kind, old.to_id, old.kind);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comment_block_refs_mirror after insert or update or delete on comment_block_refs
  for each row execute function comment_block_refs_mirror();
