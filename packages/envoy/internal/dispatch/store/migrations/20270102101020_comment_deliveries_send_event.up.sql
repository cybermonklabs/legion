-- pgmigrate:non-transactional
-- Serves the read of the attempts that one event of the feed asked for.
create index concurrently if not exists comment_deliveries_send_event
    on public.comment_deliveries (send_event_id)
    where send_event_id is not null;
