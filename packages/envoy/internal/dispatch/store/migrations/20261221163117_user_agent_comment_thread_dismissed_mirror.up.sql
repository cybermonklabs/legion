-- 20261221163117_user_agent_comment_thread_dismissed_mirror.up.sql
--
-- The mirror of user_agent_comment_thread_dismissed, the comment side of the
-- user_agent_thread_dismissed-user_agent_comment_thread_dismissed pair: a person's dismissal of a
-- moved direct thread on release 1, and its delete by a session's reply there, reach the message
-- side's mark of the same root and login (mirror_comment_dismissal_to_message, 20261221163100). A
-- dismissal of a thread that started on release 1 has no message side.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- user_agent_comment_thread_dismissed, which holds the table's writes, not its reads, for the moment
-- of the catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one writes no row of the
-- table and never sets the mirroring guard, so that release serves on this schema; rolling back
-- past it is its .down.sql.
set local lock_timeout = '500ms';

create function user_agent_comment_thread_dismissed_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_dismissal_to_message(old.comment_id, old.login);
  else
    perform public.mirror_comment_dismissal_to_message(new.comment_id, new.login);
    if tg_op = 'UPDATE' and (old.comment_id, old.login) <> (new.comment_id, new.login) then
      perform public.mirror_comment_dismissal_to_message(old.comment_id, old.login);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger user_agent_comment_thread_dismissed_mirror
  after insert or update or delete on user_agent_comment_thread_dismissed
  for each row execute function user_agent_comment_thread_dismissed_mirror();
