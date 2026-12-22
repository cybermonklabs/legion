-- 20261221163112_message_block_refs_mirror.up.sql
--
-- The mirror of message_block_refs, the message side of the message_block_refs-comment_block_refs
-- pair: each block mention a base index writes or deletes reaches the comment's of the same block,
-- target and kind (mirror_message_block_ref_to_comment, 20261221163100), its from_node as the
-- comment's node, created_at and source_seq as they are. The forms queues those writes owe are not
-- written here: the comment side's statement triggers return under the mirroring guard
-- (20261221163101), and the queue pairs carry the base's own record. A message with no issue holds
-- no block mention, as the base's index writes none for it.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- message_block_refs, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function message_block_refs_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_block_ref_to_comment(old.message_id, old.block_id, old.to_kind, old.to_id, old.kind);
  else
    perform public.mirror_message_block_ref_to_comment(new.message_id, new.block_id, new.to_kind, new.to_id, new.kind);
    if tg_op = 'UPDATE' and (old.message_id, old.block_id, old.to_kind, old.to_id, old.kind)
                         <> (new.message_id, new.block_id, new.to_kind, new.to_id, new.kind) then
      perform public.mirror_message_block_ref_to_comment(old.message_id, old.block_id, old.to_kind, old.to_id, old.kind);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger message_block_refs_mirror after insert or update or delete on message_block_refs
  for each row execute function message_block_refs_mirror();
