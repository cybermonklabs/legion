-- 20270101184651_message_deliveries_deferred_by.up.sql
--
-- message_deliveries.deferred_by: what comment_deliveries.deferred_by is for a targeted message's
-- attempt (20270101184650_comment_deliveries_deferred_by).
--
-- Its own migration, so no migration holds comment_deliveries while it waits for
-- message_deliveries: GET /api/v1/agents/known reads the two in the other order in one statement.
--
-- The column is nullable with no default, and the check is NOT VALID, so the statement writes the
-- catalog alone: it rewrites no row and scans none. It takes message_deliveries ACCESS EXCLUSIVE,
-- which it holds until the migration's transaction commits, and waits at most 3 s for that lock
-- behind a holder (lock_timeout), as 20270101184650_comment_deliveries_deferred_by does for
-- comment_deliveries. The release before names its columns in every write and reads no such
-- column, so it runs over this schema unchanged, and rolling back past it is an image rollback
-- alone.
set local lock_timeout = '3s';
alter table message_deliveries
  add column deferred_by text,
  add constraint message_deliveries_deferred_by_check
    check (deferred_by in ('listener', 'role_service')) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (deferred_by) on public.message_deliveries to dispatch_reader;
  end if;
end
$$;
