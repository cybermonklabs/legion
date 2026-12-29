-- A changed comment or message must find the posts that quote it without scanning the posts of others.
set local lock_timeout = '500ms';
create index going_request_posts_comment
    on public.going_request_posts (comment_id) where comment_id is not null;
create index going_request_posts_message
    on public.going_request_posts (message_id) where message_id is not null;
