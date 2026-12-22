-- 20261221163116_user_agent_thread_dismissed_mirror.up.sql
--
-- The mirror of user_agent_thread_dismissed, the message side of the
-- user_agent_thread_dismissed-user_agent_comment_thread_dismissed pair: a person's dismissal of a
-- moved direct thread, keyed by the thread's root and the person's login, reaches the comment side's
-- mark of the same root and login with its dismissed_at, and its delete, a base session's reply
-- clearing it among them, deletes that mark (mirror_message_dismissal_to_comment, 20261221163100).
-- The dismissal-clear triggers return under the mirroring guard (20261221163102), so the mirror's
-- own writes clear no dismissal.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- user_agent_thread_dismissed, which holds the table's writes, not its reads, for the moment of the
-- catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one never sets the
-- mirroring guard, and the trigger writes only the twin of the row its write made, so that release
-- serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function user_agent_thread_dismissed_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_dismissal_to_comment(old.message_id, old.login);
  else
    perform public.mirror_message_dismissal_to_comment(new.message_id, new.login);
    if tg_op = 'UPDATE' and (old.message_id, old.login) <> (new.message_id, new.login) then
      perform public.mirror_message_dismissal_to_comment(old.message_id, old.login);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger user_agent_thread_dismissed_mirror after insert or update or delete on user_agent_thread_dismissed
  for each row execute function user_agent_thread_dismissed_mirror();
