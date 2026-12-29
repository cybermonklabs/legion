-- A changed post must find its retained deliveries without scanning deliveries of other posts.
set local lock_timeout = '500ms';
create index kept_delivery_expiries_post
    on public.kept_delivery_expiries (post_id);
