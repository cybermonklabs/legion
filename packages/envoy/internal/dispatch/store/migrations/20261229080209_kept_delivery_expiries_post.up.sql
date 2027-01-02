-- A changed post must find its retained deliveries without scanning deliveries of other posts.
--
-- The build holds back each write to the table, for a moment: production had 206 rows there on 30 December 2026.
-- A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index kept_delivery_expiries_post
    on public.kept_delivery_expiries (post_id);
