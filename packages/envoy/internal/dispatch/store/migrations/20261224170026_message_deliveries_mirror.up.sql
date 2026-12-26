-- 20261224170026_message_deliveries_mirror.up.sql
--
-- The independent comment-address witness prevents current-target presentation changes from
-- redirecting a legacy callback. Fixed original ranges cover attempts not yet reached by the copy.
--
-- The check message_deliveries_attempt_pair refuses, once the mirror is armed, an attempt whose
-- address no reservation, fixed original range or stored comment attempt gives, and a change of an
-- assigned address (validate_message_attempt_pair, 20261224170020). It runs under the mirroring
-- guard too, since the mirror and the copy write addresses. Unarmed, it returns the row as written.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- message_deliveries, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- mirror trigger writes only the twin of the row its write made, so that release serves on this
-- schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function message_deliveries_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_delivery_to_comment(old.message_id, old.attempt);
  else
    perform public.mirror_message_delivery_to_comment(new.message_id, new.attempt);
    if tg_op = 'UPDATE' and (old.message_id, old.attempt) <> (new.message_id, new.attempt) then
      perform public.mirror_message_delivery_to_comment(old.message_id, old.attempt);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger message_deliveries_mirror after insert or update or delete on message_deliveries
  for each row execute function message_deliveries_mirror();

create trigger message_deliveries_attempt_pair before insert or update on message_deliveries
  for each row execute function public.validate_message_attempt_pair();
