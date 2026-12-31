-- 20261231015501_kept_delivery_expiry_keep_for.up.sql
--
-- How long the listener kept each copy of Dispatch's delivery of a post that it deferred for a
-- role, recorded with the copy's end.
--
--   kept_delivery_expiries.keep_for  the keep time the listener's expiry notice named
--                                    (bus.KeptCopyExpiry.KeepFor, a Go duration such as 2h0m0s),
--                                    as the notice named it, or 1h0m0s, the listener's default
--                                    window (roleholder.KeptRoleWindow), where the notice named
--                                    none (store.RecordKeptDeliveryExpiry). Null on every row
--                                    stored before this migration, and on a row the release before
--                                    it records. Dispatch reads a null, and a text bus.ParseKeepFor
--                                    does not read, as a keep time it does not know, and the
--                                    attempt's error then names no keep time.
--
-- The API reads it when it settles an attempt whose send reported after the outbox read the
-- notice (keptDeliveryEnded in internal/dispatch/api), so the attempt's error names the same keep
-- time whichever came first (model.KeptDeliveryFailure).
--
-- No stored row can fail the statement: the column is nullable with no default, so the statement
-- writes the catalog alone. It takes kept_delivery_expiries ACCESS EXCLUSIVE for that catalog write
-- alone. The release before this migration names no keep_for, and its insert names its columns, so
-- it runs over this schema unchanged, and rolling back past it is an image rollback alone.
alter table kept_delivery_expiries add column keep_for text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (keep_for) on public.kept_delivery_expiries to dispatch_reader;
  end if;
end
$$;
