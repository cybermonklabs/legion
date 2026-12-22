-- 20261221163108_message_blocks_mirror.up.sql
--
-- The mirror of message_blocks, the message side of the message_blocks-comment_blocks pair: each
-- block a base index writes, moves or removes reaches the comment's block of the same id
-- (mirror_message_block_to_comment, 20261221163100), its node as the comment's. The columns only
-- the comment side has take what the comment side's own index gives: the first new, changed,
-- moved, removed or restored block of a post in a transaction bumps comment_block_state.revision
-- once, recorded in dispatch.carried_revisions; a new, changed or restored block takes that
-- revision as its changed_revision and every other keeps its own; next_block stays one past the
-- highest block number the post holds, so a later comment index takes no carried id. Each block the
-- revision changed or removed is listed in the revision's comment_block_texts_owed row, from which
-- release 1's texts arm records the block's text; a post whose delete is set queues nothing.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- message_blocks, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function message_blocks_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_block_to_comment(old.message_id, old.block_id);
  else
    perform public.mirror_message_block_to_comment(new.message_id, new.block_id);
    if tg_op = 'UPDATE' and (old.message_id, old.block_id) <> (new.message_id, new.block_id) then
      perform public.mirror_message_block_to_comment(old.message_id, old.block_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger message_blocks_mirror after insert or update or delete on message_blocks
  for each row execute function message_blocks_mirror();
