-- 20261222153710_outbox_role_expiry_deliveries.up.sql
--
-- The receipt marks of the listeners' expiry notices (bus.KeptCopyExpiry) the outbox accepted
-- (recordKeptExpiry and markKeptExpiry in internal/dispatch/outbox/role_expiry_notices.go): one row
-- for each complete Nats-Msg-Id a notice was stored under, as Envoy's reader hands it over
-- (envoybus.KeptExpiryEvent.DeliveryID), with when it was recorded. A mark is the notice's receipt
-- identity alone, apart from the copy's expiry it reports, which outbox_role_copy_expiries and
-- kept_delivery_expiries record, and from outbox_kept_expiry_cursor: two notices of one copy under
-- two ids are two marks and one expiry, and a mark already recorded skips neither.
--
-- A new table: nothing existing is read, locked or rewritten here, and the release before this one
-- neither reads nor writes it, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`, "Rolling releases"). Nothing needs draining before a
-- rollback past 20261222153710: a row is only the receipt of a notice whose effect is recorded in
-- outbox_role_copy_expiries or kept_delivery_expiries, which the release before reads and writes as
-- this one does.
create table outbox_role_expiry_deliveries (
    delivery_id text primary key check (delivery_id <> ''),
    recorded_at timestamptz not null default now()
);
