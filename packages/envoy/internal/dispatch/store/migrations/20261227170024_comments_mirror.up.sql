-- 20261227170024_comments_mirror.up.sql
--
-- The mirror of comments, the comment side of the messages-comments pair. It acts on a moved
-- post's comment alone (comments.moved): a comment carried from a message, and a comment that
-- answers or replies in a moved post's thread, which comments_moved_mark marks at its insert. Each
-- insert, update and delete of such a comment reaches the message of the same id in the writer's
-- transaction (mirror_comment_to_message, 20261227170020); a reply the message side lacks is carried
-- there whole, after its parent, with its attempts and side records (mirror_carry_comment), so the
-- message side's thread and message_deliveries.reply_id hold it. Its message target is
-- session:<direct_session_id> where it has no issue, and on an issue the one mention, of a session
-- or of a role, that it was written with, or its one mention where it was written with none, and
-- none where it was written with several; a message the mirror carried keeps the target it was
-- written with. A comment that starts a new conversation is unmarked and has no message side.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comments, which holds the table's writes, not its reads, for the moment of the catalog write, and
-- reads no row. Half a second, shorter than deadlock_timeout, makes this migration give up first
-- with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the trigger returns for each of its comment writes and that release serves on
-- this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function comments_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  if tg_op = 'DELETE' then
    if not old.moved then
      return null;
    end if;
  elsif not new.moved then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_to_message(old.id);
  else
    perform public.mirror_carry_comment(new.id);
    perform public.mirror_comment_to_message(new.id);
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comments_mirror after insert or update or delete on comments
  for each row execute function comments_mirror();
