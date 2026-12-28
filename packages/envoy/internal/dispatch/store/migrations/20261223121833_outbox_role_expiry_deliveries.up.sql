-- 20261223121833_outbox_role_expiry_deliveries.up.sql
--
-- The receipt marks of the listeners' expiry notices (bus.KeptCopyExpiry) the outbox accepted
-- (recordKeptExpiry and markKeptExpiry in internal/dispatch/outbox/role_expiry_notices.go): one row
-- for each complete Nats-Msg-Id a notice was stored under, as Envoy's reader hands it over
-- (envoybus.KeptExpiryEvent.DeliveryID), with when it was recorded. A mark is the notice's receipt
-- identity alone, apart from the copy's expiry it reports, which outbox_role_copy_expiries and
-- kept_delivery_expiries record, and from outbox_kept_expiry_cursor: two notices of one copy under
-- two ids are two marks and one expiry, and a mark already recorded skips neither.
--
-- A row is keyed by delivery_key, the SHA-256 of the id's bytes, 32 bytes at any length, and keeps
-- the complete id in delivery_id, as bytes: NATS takes an id of any bytes, and a text column refuses
-- one that is not UTF-8, which would hold the cursor before that notice. The id holds the role's
-- name (bus.KeptExpiryMsgID), which has no length bound, and a B-tree index entry holds at most 2704
-- bytes, so a key on the id itself would refuse the mark of a long-named role's notice, roll back
-- the transaction that records its expiry and stop the reader on that notice. Two ids under one key
-- would be a SHA-256 collision.
--
-- A new table: nothing existing is read, locked or rewritten here, and the release before this one
-- neither reads nor writes it, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`, "Rolling releases"). Nothing needs draining before a
-- rollback past 20261223121833: a row is only the receipt of a notice whose effect is recorded in
-- outbox_role_copy_expiries or kept_delivery_expiries, which the release before reads and writes as
-- this one does.
create table outbox_role_expiry_deliveries (
    delivery_key bytea primary key,
    delivery_id bytea not null check (octet_length(delivery_id) > 0),
    recorded_at timestamptz not null default now()
);
