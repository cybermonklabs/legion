-- 20261224234618_kept_delivery_expiry_causes.up.sql
--
-- Why each copy of Dispatch's delivery of a post that the listener deferred for a role ended.
--
--   kept_delivery_expiries.cause          the cause the listener's expiry notice named
--                                         (bus.KeptCopyExpiry.Cause): expired, delivery_mode,
--                                         key_conflict or too_large, or unknown
--                                         (store.KeptDeliveryUnknown) for any other, also one that
--                                         holds text PostgreSQL does not store
--                                         (keptDeliveryEndOf in internal/dispatch/outbox). A
--                                         notice that named none, from a listener of an earlier
--                                         release, is recorded as expired, the end of the copy's
--                                         keep time, which it means
--                                         (store.RecordKeptDeliveryExpiry). Null on every row
--                                         stored before this migration, and on a row the release
--                                         before it records; Dispatch reads a null, and unknown, as
--                                         the end of the copy's keep time.
--   kept_delivery_expiries.delivery_mode  for a delivery_mode cause, the delivery mode the
--                                         role's holder does not advertise, where the listener
--                                         read it and PostgreSQL stores it. Null otherwise; the
--                                         attempt's error then names the attempt's own mode.
--
-- A repeated notice of the copy keeps the cause and the mode first recorded, also a mode of none.
-- A row that holds no cause, which an earlier release recorded, takes the cause and the mode of
-- the repeat (store.RecordKeptDeliveryExpiry). The API reads both
-- when it settles an attempt whose send reported after the outbox read the notice
-- (keptDeliveryEnded in internal/dispatch/api), so the attempt's error names the same cause
-- whichever came first.
--
-- No stored row can fail the statement: both columns are nullable with no default, so the
-- statement writes the catalog alone, and the census answers 0. It takes kept_delivery_expiries
-- ACCESS EXCLUSIVE, which it holds until the migration's transaction commits. The statement waits
-- at most 3 s for that lock behind a holder (lock_timeout), so it does not hold up the outbox's
-- records and the API's reads of the table behind it for longer; the runner takes a refusal
-- (SQLSTATE 55P03) as a lock timeout and runs the migration again, within its retry budget
-- (pgmigrate.RetryLockTimeouts). The release before this migration names neither column, so it
-- runs over this schema unchanged, and rolling back past it is an image rollback alone.
set local lock_timeout = '3s';
alter table kept_delivery_expiries add column cause text, add column delivery_mode text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cause, delivery_mode) on public.kept_delivery_expiries to dispatch_reader;
  end if;
end
$$;
