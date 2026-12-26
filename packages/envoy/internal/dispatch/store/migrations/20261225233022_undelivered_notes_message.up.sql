-- pgmigrate:non-transactional
-- The late-mark repair reads only one message's source notes, in canonical source order.
-- A deferred concurrent build leaves serving writes available; until it is valid the read stays correct.
create index concurrently if not exists outbox_role_undelivered_notes_message
    on public.outbox_role_undelivered_notes (message_id, event_id, role);
