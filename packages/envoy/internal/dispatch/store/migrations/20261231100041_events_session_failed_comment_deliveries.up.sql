-- pgmigrate:non-transactional
-- 20261231100041_events_session_failed_comment_deliveries.up.sql
--
-- The index behind the look-up of an agent's failed deliveries, for the attempts of a comment: by the agent whose request
-- opened the attempt, newest first. events_session_failed_message_deliveries keeps those of a message, so no event stands in
-- both, and the save of any other event pays for the condition alone.
-- dispatch_session_failed_delivery_event_keys (20261231100050) reads both indexes.
--
-- Until the background job has built it (store/background-index-builds.md) that function reads events without it, and no
-- release calls the function yet. A concurrent build waits for no ordinary read or write.
create index concurrently if not exists events_session_failed_comment_deliveries
    on public.events ((actor->>'id'), created_at desc)
    where actor->>'kind' = 'session' and type = 'comment.delivery' and payload->>'state' = 'failed';
