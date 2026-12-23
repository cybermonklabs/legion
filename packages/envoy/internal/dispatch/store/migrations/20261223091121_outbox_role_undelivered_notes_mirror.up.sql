-- 20261223091121_outbox_role_undelivered_notes_mirror.up.sql
--
-- The mirror of outbox_role_undelivered_notes, a pair of columns of one row: a posted note, a moved
-- post, is named by comment_id beside message_id (20261223091017), each written from the other where
-- the writer set one (mirror_role_note, 20261223091100). The base sets message_id, and the row then
-- names the comment of the same id too; release 1 sets comment_id, which names its own note, a post
-- that starts a conversation and has no message side, so message_id follows it only for a moved
-- post. The update of the row's other column fires this trigger again under the mirroring guard,
-- which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- outbox_role_undelivered_notes, which holds the table's writes, not its reads, for the moment of
-- the catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one never sets the
-- mirroring guard, and the trigger writes only the column comment_id beside the one its write made,
-- which that release does not read, so it serves on this schema; rolling back past it is its
-- .down.sql.
set local lock_timeout = '500ms';

create function outbox_role_undelivered_notes_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' or tg_op = 'DELETE' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if (tg_op = 'INSERT' and new.message_id is not null)
     or (tg_op = 'UPDATE' and old.message_id is distinct from new.message_id) then
    perform public.mirror_role_note(new.event_id, new.role, 'message');
  elsif (tg_op = 'INSERT' and new.comment_id is not null)
     or (tg_op = 'UPDATE' and old.comment_id is distinct from new.comment_id) then
    perform public.mirror_role_note(new.event_id, new.role, 'comment');
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger outbox_role_undelivered_notes_mirror after insert or update or delete on outbox_role_undelivered_notes
  for each row execute function outbox_role_undelivered_notes_mirror();
