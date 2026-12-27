-- 20261227170027_comment_deliveries_mirror.up.sql
--
-- A comment attempt's alias and full address remain associated when mentions change, including
-- when a moved post has several targets and its message presentation names none.
--
-- The check comment_deliveries_attempt_pair refuses, once the mirror is armed, an attempt whose
-- address no reservation or verified original pair gives, and a change of an assigned address
-- (validate_comment_attempt_pair, 20261227170020). It runs under the mirroring guard too, since the
-- mirror and the copy write addresses. Unarmed, it returns the row as written.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comment_deliveries, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one marks no comment and never sets the
-- mirroring guard, so the mirror trigger writes nothing for its writes until the copy carries a
-- post, and that release serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function comment_deliveries_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_comment_delivery_to_message(old.comment_id, old.target, old.attempt);
  else
    perform public.mirror_comment_delivery_to_message(new.comment_id, new.target, new.attempt);
    if tg_op = 'UPDATE' and (old.comment_id, old.target, old.attempt) <> (new.comment_id, new.target, new.attempt) then
      perform public.mirror_comment_delivery_to_message(old.comment_id, old.target, old.attempt);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger comment_deliveries_mirror after insert or update or delete on comment_deliveries
  for each row execute function comment_deliveries_mirror();

create trigger comment_deliveries_attempt_pair before insert or update on comment_deliveries
  for each row execute function public.validate_comment_attempt_pair();
