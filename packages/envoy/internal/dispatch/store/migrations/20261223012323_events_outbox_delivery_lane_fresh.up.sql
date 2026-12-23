-- pgmigrate:non-transactional
-- Fresh rows sort on id alone within a lane. PostgreSQL need not treat a NULL retry timestamp
-- as an equality prefix of the retry index to seek directly into either lane.
create index concurrently if not exists events_outbox_delivery_lane_fresh
  on events ((type = 'controller.feed'), id)
  where published_at is null and next_attempt_at is null and (payload ->> 'pending') is distinct from 'true';
