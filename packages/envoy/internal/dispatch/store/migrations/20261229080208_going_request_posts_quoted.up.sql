-- A changed comment or message must find the posts that quote it without scanning the posts of others.
--
-- Both builds hold back each write to the table, for a moment: production had no row there on 30 December 2026.
-- A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index going_request_posts_comment
    on public.going_request_posts (comment_id) where comment_id is not null;
-- squawk-ignore require-concurrent-index-creation
create index going_request_posts_message
    on public.going_request_posts (message_id) where message_id is not null;
