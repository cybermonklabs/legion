-- 20261221163122_kept_delivery_expiries_mirror.up.sql
--
-- The mirror of kept_delivery_expiries, a pair of rows of one table: a kept delivery's expiry of a
-- moved post, recorded on a post_kind 'message' row, is recorded on the 'comment' row of the same
-- envelope, role and post too, and the other way round, with forward_unconfirmed and recorded_at
-- as they are, and a delete deletes the twin (mirror_kept_expiry, 20261221163100). An expiry of a
-- post that started on release 1 has no message row. The twin's write fires this trigger again
-- under the mirroring guard, which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- kept_delivery_expiries, which holds the table's writes, not its reads, for the moment of the
-- catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). The release before this one never sets the
-- mirroring guard, and the trigger writes only the twin of the row its write made, so that release
-- serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function kept_delivery_expiries_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_kept_expiry(old.envelope_id, old.role, old.post_kind, old.post_id);
  else
    perform public.mirror_kept_expiry(new.envelope_id, new.role, new.post_kind, new.post_id);
    if tg_op = 'UPDATE' and (old.envelope_id, old.role, old.post_kind, old.post_id)
                         <> (new.envelope_id, new.role, new.post_kind, new.post_id) then
      perform public.mirror_kept_expiry(old.envelope_id, old.role, old.post_kind, old.post_id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger kept_delivery_expiries_mirror after insert or update or delete on kept_delivery_expiries
  for each row execute function kept_delivery_expiries_mirror();
