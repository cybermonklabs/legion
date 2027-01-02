-- 20261231015501_kept_delivery_expiry_keep_for.up.sql
--
-- How long the listener kept each copy of Dispatch's delivery of a post that it deferred for a
-- role, recorded with the copy's end.
--
--   kept_delivery_expiries.keep_for  how long the listener kept the copy, in one form, as
--                                    time.Duration.String gives it (keptDeliveryEndOf in
--                                    internal/dispatch/outbox): the keep time the listener's
--                                    expiry notice named (bus.KeptCopyExpiry.KeepFor), such as
--                                    2h0m0s; 1h0m0s, the listener's default window
--                                    (roleholder.KeptRoleWindow), where the notice named none; and
--                                    unknown (store.KeptDeliveryUnknown) where it named one that
--                                    bus.ParseKeepFor does not read, also an empty one or null
--                                    (bus.KeptCopyExpiry.NamesKeepFor) and one that holds text
--                                    PostgreSQL does not store. A repeated notice of the copy
--                                    keeps the keep time first recorded. Null on every row stored
--                                    before this migration, and on a row the release before it
--                                    records. Dispatch reads a null, and unknown, as a keep time it
--                                    does not know, and the attempt's error then names no keep
--                                    time.
--
-- The API reads it when it settles an attempt whose send reported after the outbox read the
-- notice (keptDeliveryEnded in internal/dispatch/api), so the attempt's error names the same keep
-- time whichever came first (model.KeptDeliveryFailure).
--
-- No stored row can fail the statement: the column is nullable with no default, so the statement
-- writes the catalog alone. It takes kept_delivery_expiries ACCESS EXCLUSIVE, which it holds until
-- the migration's transaction commits. The statement waits at most 3 s for that lock behind a
-- holder (lock_timeout), so it does not hold up the outbox's records and the API's reads of the
-- table behind it for longer; the runner takes a refusal (SQLSTATE 55P03) as a lock timeout and
-- runs the migration again, within its retry budget (pgmigrate.RetryLockTimeouts). The release
-- before this migration names no keep_for, and its insert names its columns, so it runs over this
-- schema unchanged, and rolling back past it is an image rollback alone.
set local lock_timeout = '3s';
alter table kept_delivery_expiries add column keep_for text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (keep_for) on public.kept_delivery_expiries to dispatch_reader;
  end if;
end
$$;
