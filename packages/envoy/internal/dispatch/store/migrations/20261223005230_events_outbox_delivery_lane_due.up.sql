-- pgmigrate:non-transactional
-- Seek due feeds without reading ordinary retries from the legacy index.
create index concurrently if not exists events_outbox_delivery_lane_due
  on events (next_attempt_at, id)
  where published_at is null and next_attempt_at is not null and (payload ->> 'pending') is distinct from 'true'
    and type = 'controller.feed';
