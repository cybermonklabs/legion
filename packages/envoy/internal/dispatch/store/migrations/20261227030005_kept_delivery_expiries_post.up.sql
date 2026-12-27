-- pgmigrate:non-transactional
-- A changed post must find its retained deliveries without scanning deliveries of other posts.
create index concurrently if not exists kept_delivery_expiries_post
    on public.kept_delivery_expiries (post_id);
