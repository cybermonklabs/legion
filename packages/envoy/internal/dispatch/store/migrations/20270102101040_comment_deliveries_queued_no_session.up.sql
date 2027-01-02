-- pgmigrate:non-transactional
-- Serves the pass that fails an attempt whose kept copy ended before the attempt named its envelope: the attempts that wait as queued
-- with no session and no answer, which are few. The end can stand on another attempt of the same mention, so the condition does
-- not ask for it.
create index concurrently if not exists comment_deliveries_queued_no_session
    on public.comment_deliveries (comment_id, target, attempt)
    where state = 'queued' and session_id is null and reply_id is null;
