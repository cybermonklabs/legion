-- pgmigrate:non-transactional
-- Serves the read of an attempt by the key of its sending, which the message that is sent carries.
create index concurrently if not exists comment_deliveries_send_key
    on public.comment_deliveries (send_key)
    where send_key is not null;
