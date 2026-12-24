-- 20261224170108_item_person_mentions_mirror.up.sql
--
-- The mirror of item_person_mentions, a pair of rows of one table: a person named on a moved post,
-- on a message_id row, is named on the comment_id row of the same post and person too, with the
-- same writer, and the other way round (mirror_person_mention, 20261224170104). So the release
-- before this one, which reads the message_id rows of an issue's messages, and this release, which
-- reads the comment_id rows, each find who a moved post names, whichever build wrote it. A row of
-- an ask has no twin. The twin's write fires this trigger again under the mirroring guard, which
-- returns at once. It comes before the arm (20261224170109), as every mirror does.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- item_person_mentions, which holds the table's writes, not its reads, for the moment of the
-- catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one never sets the
-- mirroring guard, and the trigger writes only the twin of the row its write made, so that release
-- serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function item_person_mentions_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op <> 'INSERT' then
    if old.message_id is not null then
      perform public.mirror_person_mention(old.message_id, old.login, 'message');
    elsif old.comment_id is not null then
      perform public.mirror_person_mention(old.comment_id, old.login, 'comment');
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.message_id is not null then
      perform public.mirror_person_mention(new.message_id, new.login, 'message');
    elsif new.comment_id is not null then
      perform public.mirror_person_mention(new.comment_id, new.login, 'comment');
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger item_person_mentions_mirror after insert or update or delete on item_person_mentions
  for each row execute function item_person_mentions_mirror();
