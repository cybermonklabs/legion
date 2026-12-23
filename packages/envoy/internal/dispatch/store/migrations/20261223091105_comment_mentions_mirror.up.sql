-- 20261223091105_comment_mentions_mirror.up.sql
--
-- The mirror of comment_mentions, the comment side of the messages-comment_mentions pair: a carried
-- message's target, with an attempt, is the mention of its comment, which the messages and
-- message_deliveries mirrors write. A mention written on a moved reply on an issue, in the
-- transaction that carried the reply to the message side or once the reply has its comment.created
-- event, decides the reply's message target again (mirror_comment_mentions_to_message,
-- 20261223091100): its one mention of a session or of a role, or none where it has several. Where
-- the target changes, the message side's attempts of the old target go and the reply's attempts to
-- the new one are carried, so no stray attempt stays on the message side. A post carried from a
-- message keeps the target its message holds.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_mentions, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the trigger writes nothing for its writes and that release serves on this
-- schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function comment_mentions_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_mentions_to_message(old.comment_id);
  else
    perform public.mirror_comment_mentions_to_message(new.comment_id);
    if tg_op = 'UPDATE' and old.comment_id <> new.comment_id then
      perform public.mirror_comment_mentions_to_message(old.comment_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comment_mentions_mirror after insert or update or delete on comment_mentions
  for each row execute function comment_mentions_mirror();
