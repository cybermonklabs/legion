-- 20261221163125_user_issue_state_mirror.up.sql
--
-- The mirror of user_issue_state.dismissed, a pair of entries of one row: each pin of a moved post,
-- pinned_items:message:<id>, stands beside pinned_items:comment:<id> in the person's dismissed list
-- of the issue, and the other way round for a moved post, each added or dropped with its twin
-- (mirror_issue_pins, 20261221163100). A pin of a post that started on release 1 has no message
-- entry. The update of the row fires this trigger again under the mirroring guard, which returns at
-- once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- user_issue_state, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one reads each entry by its own form and
-- never sets the mirroring guard, so it serves on this schema; rolling back past it is its
-- .down.sql.
set local lock_timeout = '500ms';

create function user_issue_state_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
  v_old jsonb := '[]';
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' or tg_op = 'DELETE' then
    return null;
  end if;
  if tg_op = 'UPDATE' then
    if old.dismissed is not distinct from new.dismissed then
      return null;
    end if;
    v_old := old.dismissed;
  end if;
  if not (new.dismissed::text like '%pinned_items:%' or v_old::text like '%pinned_items:%') then
    return null;
  end if;
  v_saved := public.mirror_enter();
  perform public.mirror_issue_pins(new.login, new.issue_key, v_old, new.dismissed);
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger user_issue_state_mirror after insert or update or delete on user_issue_state
  for each row execute function user_issue_state_mirror();
