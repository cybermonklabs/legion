-- A server of the release that reads these columns fails without them, so run this only once none is
-- left. It also forgets each round that is not at its end. The release before reads the list whole
-- when its next complete read is due, at the latest an hour after the last one.
begin;

alter table public.merge_window_reconcile_attempts
  drop constraint if exists merge_window_reconcile_attempts_list_place,
  drop column if exists list_cursor,
  drop column if exists list_after,
  drop column if exists list_started_at,
  drop column if exists list_base_sha,
  drop column if exists list_base_moved_at;

delete from schema_migrations where version = 20261230124500;

commit;
