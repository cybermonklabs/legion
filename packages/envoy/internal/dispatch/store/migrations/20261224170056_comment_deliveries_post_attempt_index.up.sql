-- pgmigrate:non-transactional
-- One legacy callback address names one complete comment address. Nullable historical aliases
-- stay outside the index while the bounded copy assigns them. Concurrent construction permits
-- ordinary delivery reads and writes; a duplicate alias refuses the build rather than renumbering.
create unique index concurrently if not exists comment_deliveries_post_attempt
  on public.comment_deliveries (comment_id, post_attempt) where post_attempt is not null;
