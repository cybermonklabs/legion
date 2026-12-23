-- 20261223091106_message_deliveries_mirror.up.sql
--
-- The mirror of message_deliveries, the message side of the message_deliveries-comment_deliveries
-- pair: each attempt of a message reaches the comment's attempt to the message's target with the
-- same number (mirror_message_delivery_to_comment, 20261223091100), every column copied as it is,
-- claimed_at among them, so both builds read one claim series, and an empty session_id as no
-- session. The attempt's reply is carried first where the copy has not reached it. An accepted
-- attempt gives the comment its row of comment_acceptances (20261223091009). The first attempt
-- gives the comment the mention of the target with its mode; an attempt of a role post with no
-- issue that names a session moves the thread's owner to the first session an attempt reached,
-- once, recording each move in comment_owner_moves for the graph census.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- message_deliveries, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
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
