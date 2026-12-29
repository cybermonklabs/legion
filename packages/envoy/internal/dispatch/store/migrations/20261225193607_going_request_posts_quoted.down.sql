-- Without these indexes the propagation can scan unrelated rows.
set local lock_timeout = '500ms';
drop index if exists public.going_request_posts_comment, public.going_request_posts_message;
