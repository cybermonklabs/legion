-- 20261223091119_comment_send_request_keys_mirror.up.sql
--
-- The mirror of comment_send_request_keys, the comment side of the
-- message_send_request_keys-comment_send_request_keys pair: a Send request key that release 1 keeps
-- for a moved post is kept on its message too, and its delete deletes it
-- (mirror_comment_send_key_to_message, 20261223091100). A key of a post that started on release 1
-- has no message side.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_send_request_keys, which holds the table's writes, not its reads, for the moment of the
-- catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one writes no row of the
-- table and never sets the mirroring guard, so that release serves on this schema; rolling back
-- past it is its .down.sql.
set local lock_timeout = '500ms';

create function comment_send_request_keys_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_send_key_to_message(old.comment_id);
  else
    perform public.mirror_comment_send_key_to_message(new.comment_id);
    if tg_op = 'UPDATE' and old.comment_id <> new.comment_id then
      perform public.mirror_comment_send_key_to_message(old.comment_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comment_send_request_keys_mirror after insert or update or delete on comment_send_request_keys
  for each row execute function comment_send_request_keys_mirror();
