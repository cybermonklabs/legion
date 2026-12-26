-- pgmigrate:non-transactional
-- A changed message must find the posts that quote it without scanning posts of other messages.
create index concurrently if not exists going_request_posts_message
    on public.going_request_posts (message_id) where message_id is not null;
