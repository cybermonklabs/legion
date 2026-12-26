-- pgmigrate:non-transactional
-- A changed comment must find the posts that quote it without scanning posts of other comments.
create index concurrently if not exists going_request_posts_comment
    on public.going_request_posts (comment_id) where comment_id is not null;
