-- 20261224234618_kept_delivery_expiry_causes.up.sql
--
-- Why each copy of Dispatch's delivery of a post that the listener deferred for a role ended.
--
--   kept_delivery_expiries.cause          the cause the listener's expiry notice named
--                                         (bus.KeptCopyExpiry.Cause): expired, delivery_mode,
--                                         key_conflict or too_large. Null on a row whose notice named
--                                         none, from a listener of an earlier release, and on
--                                         every row stored before this migration; Dispatch
--                                         reads a null as the end of the copy's hour.
--   kept_delivery_expiries.delivery_mode  for a delivery_mode cause, the delivery mode the
--                                         role's holder does not advertise, where the listener
--                                         read it. Null otherwise.
--
-- The API reads both when it settles an attempt whose send reported after the outbox read the
-- notice (keptDeliveryEnded in internal/dispatch/api), so the attempt's error names the same cause
-- whichever came first.
--
-- No stored row can fail the statement: both columns are nullable with no default, so the
-- statement writes the catalog alone, and the census answers 0. It takes kept_delivery_expiries
-- ACCESS EXCLUSIVE for that catalog write alone. The release before this migration names neither
-- column, so it runs over this schema unchanged, and rolling back past it is an image rollback
-- alone.
alter table kept_delivery_expiries add column cause text, add column delivery_mode text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cause, delivery_mode) on public.kept_delivery_expiries to dispatch_reader;
  end if;
end
$$;
