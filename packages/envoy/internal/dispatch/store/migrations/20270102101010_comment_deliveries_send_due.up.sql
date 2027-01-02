-- pgmigrate:non-transactional
-- Serves the sender's read of the attempts that are due: those with a sending that has not ended, by the time of the next try.
create index concurrently if not exists comment_deliveries_send_due
    on public.comment_deliveries (send_next_try_at)
    where send_key is not null and send_ended_at is null;
