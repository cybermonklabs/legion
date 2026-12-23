-- 20261223091123_request_keys_mirror.up.sql
--
-- The mirror of request_keys, a pair of keys of one row's recovery point: a keyed message write's
-- recovery point, which names its post as message_id, names the comment of the same id as comment_id
-- beside it (mirror_request_key, 20261223091100), so release 1's replay of the key reads the post it
-- made. Only a point that names a message is paired: release 1's own points name comment_id alone,
-- and a message_id there would make the base read them as owed message sends
-- (request_keys_owed_sends). The release before this one decodes the point into a struct that
-- ignores a member it does not know. The update of the row fires this trigger again under the
-- mirroring guard, which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- request_keys, which holds the table's writes, not its reads, for the moment of the catalog write,
-- and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give up first
-- with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, so it
-- serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function request_keys_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' or tg_op = 'DELETE'
     or not coalesce(new.recovery ? 'message_id', false) then
    return null;
  end if;
  v_saved := public.mirror_enter();
  perform public.mirror_request_key(new.login, new.idempotency_key);
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger request_keys_mirror after insert or update or delete on request_keys
  for each row execute function request_keys_mirror();
