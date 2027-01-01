-- 20270101220547_comment_deliveries_deferred_by.up.sql
--
-- comment_deliveries.deferred_by: the component that keeps the attempt for the next holder of its
-- role, which no live session held when Dispatch sent it. 'listener' is the Envoy listener, which
-- keeps the post for the listener's window, one hour by default; 'role_service' is Envoy's role
-- service, which keeps it for 72 hours, where DISPATCH_ROLE_DELIVERY=service. The API's relay
-- writes it in the statement that settles the attempt queued, and the dashboard words the attempt
-- and the failure of its expiry by it. Null on every other attempt, and on one that a build before
-- this one kept: that build does not know the column, so the dashboard names no keep time for it.
--
-- Its own migration, apart from message_deliveries' (20270101220548): GET /api/v1/agents/known
-- reads message_deliveries and then comment_deliveries in one statement, so a migration that held
-- one of the two ACCESS EXCLUSIVE while it waited for the other could deadlock with it. This one
-- locks comment_deliveries alone.
--
-- The column is nullable with no default, and the check is NOT VALID, so the statement writes the
-- catalog alone: it rewrites no row and scans none. Every stored row holds null, which the check
-- admits. It takes comment_deliveries ACCESS EXCLUSIVE, which it holds until the migration's
-- transaction commits, and waits at most 3 s for that lock behind a holder (lock_timeout); the
-- runner takes a refusal (SQLSTATE 55P03) as a lock timeout and runs the migration again, within
-- its retry budget (pgmigrate.RetryLockTimeouts). The release before names its columns in every
-- write and reads no such column, so it runs over this schema unchanged, and rolling back past it
-- is an image rollback alone.
set local lock_timeout = '3s';
alter table comment_deliveries
  add column deferred_by text,
  add constraint comment_deliveries_deferred_by_check
    check (deferred_by in ('listener', 'role_service')) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (deferred_by) on public.comment_deliveries to dispatch_reader;
  end if;
end
$$;
