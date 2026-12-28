-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- The late-mark repair reads only one message's source notes, in canonical source order.
-- squawk-ignore require-concurrent-index-creation
create index outbox_role_undelivered_notes_message
    on public.outbox_role_undelivered_notes (message_id, event_id, role);
