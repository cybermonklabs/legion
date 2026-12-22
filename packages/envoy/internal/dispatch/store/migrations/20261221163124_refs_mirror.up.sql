-- 20261221163124_refs_mirror.up.sql
--
-- The mirror of refs, a pair of rows of one table: a moved post's own references, its from_kind
-- 'message' rows, are its from_kind 'comment' rows of the same target too, and the other way round,
-- each column as it is (mirror_message_ref_to_comment, mirror_comment_ref_to_message,
-- 20261221163100), so both builds read the post's references as each indexed them, and a delete
-- deletes the twin. The forms queue a delete owes is not written for the twin: refs_forms_owed_delete
-- returns under the mirroring guard (20261221163101), and the queue pair carries the writer's own
-- record. A row of any other kind is left alone, and so are the references of a post with no
-- issue, which it keeps on the comment side alone, as it keeps its reference queues. The twin's
-- write fires this trigger again under the guard, which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- refs, which holds the table's writes, not its reads, for the moment of the catalog write, and
-- reads no row. Half a second, shorter than deadlock_timeout, makes this migration give up first
-- with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function refs_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
  v_uuid constant text := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op <> 'INSERT' and old.from_kind in ('message', 'comment') and old.from_id ~ v_uuid then
    if old.from_kind = 'message' then
      perform public.mirror_message_ref_to_comment(old.from_id::uuid, old.to_kind, old.to_id);
    else
      perform public.mirror_comment_ref_to_message(old.from_id::uuid, old.to_kind, old.to_id);
    end if;
  end if;
  if tg_op <> 'DELETE' and new.from_kind in ('message', 'comment') and new.from_id ~ v_uuid then
    if new.from_kind = 'message' then
      perform public.mirror_message_ref_to_comment(new.from_id::uuid, new.to_kind, new.to_id);
    else
      perform public.mirror_comment_ref_to_message(new.from_id::uuid, new.to_kind, new.to_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger refs_mirror after insert or update or delete on refs
  for each row execute function refs_mirror();
