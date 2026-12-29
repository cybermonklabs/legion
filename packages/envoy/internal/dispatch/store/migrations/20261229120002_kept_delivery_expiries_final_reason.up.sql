-- 20261229120002_kept_delivery_expiries_final_reason.up.sql
--
-- kept_delivery_expiries.final_reason is Envoy's word for how a message that its role service held ended
-- for good: "expired", "recipient_refused", or a word that this release does not know. It is null for a
-- copy that ended with no final word, as each copy on the listener's kept lane does. The relay reads it
-- when the notice of the end came before the answer to the send (store.ReadKeptDeliveryExpiry).
--
-- Expand only: a nullable column with no default, which rewrites no row. The release before this one
-- neither reads nor writes it, so rolling back past this migration is an image rollback alone.
alter table kept_delivery_expiries add column final_reason text;

grant select (final_reason) on kept_delivery_expiries to dispatch_reader;
