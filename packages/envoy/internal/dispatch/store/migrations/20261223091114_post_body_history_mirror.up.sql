-- 20261223091114_post_body_history_mirror.up.sql
--
-- The mirror of post_body_history, a pair of rows of one table: each body a moved post's edit or
-- delete keeps, on its message_id row, is kept on a comment_id row of the same version too, and the
-- other way round, paired by the post's id and the edited_at and edited_by that date and attribute
-- the version (mirror_message_history_to_comment, mirror_comment_history_to_message,
-- 20261223091100); the table has no unique key there, so a twin is inserted only where none of that
-- version stands. A history row of a message the copy has not reached carries the message whole
-- first, so the comment_id row's foreign key holds. The twin's write fires this trigger again under
-- the mirroring guard, which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- post_body_history, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function post_body_history_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op <> 'INSERT' then
    if old.message_id is not null then
      perform public.mirror_message_history_to_comment(old.message_id, old.edited_at, old.edited_by);
    else
      perform public.mirror_comment_history_to_message(old.comment_id, old.edited_at, old.edited_by);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.message_id is not null then
      perform public.mirror_message_history_to_comment(new.message_id, new.edited_at, new.edited_by);
    else
      perform public.mirror_comment_history_to_message(new.comment_id, new.edited_at, new.edited_by);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger post_body_history_mirror after insert or update or delete on post_body_history
  for each row execute function post_body_history_mirror();
