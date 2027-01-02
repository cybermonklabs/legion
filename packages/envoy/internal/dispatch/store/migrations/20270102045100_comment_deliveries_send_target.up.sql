-- pgmigrate:non-transactional
-- Serves the read of the deliveries that are on their way to one session, from the start of its answers list's window.
create index concurrently if not exists comment_deliveries_send_target
    on public.comment_deliveries (target, send_queued_at)
    where send_key is not null;
