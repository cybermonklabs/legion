-- A server of the release that reads these columns fails without them, so run this only once none is
-- left. The release before starts each owed complete read at the next pass, as it did.
alter table public.merge_window_reconcile_attempts
  drop column complete_read_failures,
  drop column complete_read_wait;
delete from schema_migrations where version = 20270102060000;
