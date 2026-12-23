-- 20261223091118_message_send_request_keys_mirror.up.sql
--
-- The mirror of message_send_request_keys, the message side of the
-- message_send_request_keys-comment_send_request_keys pair: a moved post's Send request key, kept by
-- the base's keyed Send of a message, is kept on the comment of the same id too, and its delete
-- deletes it (mirror_message_send_key_to_comment, 20261223091100), so a repeat of the Send that
-- release 1 answers finds the first post.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- message_send_request_keys, which holds the table's writes, not its reads, for the moment of the
-- catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one never sets the
-- mirroring guard, and the trigger writes only the twin of the row its write made, so that release
-- serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function message_send_request_keys_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_send_key_to_comment(old.message_id);
  else
    perform public.mirror_message_send_key_to_comment(new.message_id);
    if tg_op = 'UPDATE' and old.message_id <> new.message_id then
      perform public.mirror_message_send_key_to_comment(old.message_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger message_send_request_keys_mirror after insert or update or delete on message_send_request_keys
  for each row execute function message_send_request_keys_mirror();
