-- replaces: 0158_message_delivery_urgency.up.sql sha256:9752b5dcd1c6fd5d7ee4902ce4a55ee59af420a349a5d0d48cbcf11a519a8ed7
--
-- 0158_message_delivery_urgency.up.sql The urgency a targeted message was sent with, kept on its
-- attempt row. The outbox relay sends each attempt and reads its urgency from that row
-- (api/relay_message_intent.go, messageRelay.inspectAndClaim), so it hands the listener the
-- urgency the person chose rather than none. A
-- direct message's attempt 1 is written in the transaction that stores the message, with the
-- request's urgency; a broadcast recipient's carries none, as a broadcast has none. It is
-- internal: no API read selects it. Nullable with no default, so the release before this one,
-- which names no urgency in its inserts, rolls beside it, and a resumed attempt such a release
-- wrote goes out without an urgency, as its first send did. The column and its check are two
-- statements: an inline check is validated at once, which reads every row of the table under its
-- ACCESS EXCLUSIVE lock, while `not valid` writes the catalog alone and still refuses every row
-- written or updated after it (`internal/dispatch/store/README.md`). No
-- release validates it: every row below it carries no urgency at all.
--
-- An attempt a person's Retry opens records no urgency and sends none. The column writes the
-- catalog alone and refuses and rewrites no row. The outbox's adoption reads the pending message
-- attempts through 0138's message_deliveries_pending (outbox/intents_adoption.go), and each read
-- of urgency takes one message's attempts by message_id, which leads message_deliveries_pkey
-- (api/relay_message_intent.go, messageRelay.inspectAndClaim; api/message_delivery.go,
-- recordPendingMessageDelivery), so this migration builds no index of its own. It is additive, so
-- rolling back past it is an image rollback alone.
-- replaces: 0158_message_delivery_urgency.up.sql sha256:576b3b82d65e04930aa16e190d7f8ad38631942041a3a377caf6b7b885d67dec
-- replaces: 0158_message_delivery_urgency.up.sql sha256:6761eaf14db1bafed8a37e07e3fb3523941eac8be2d16e8d349c63c7fc650405
alter table message_deliveries add column urgency text;
alter table message_deliveries add constraint message_deliveries_urgency_check
  check (urgency in ('low', 'med', 'high', 'blocking')) not valid;
