-- pgmigrate:non-transactional
-- A project with no feeds seeks an empty partial index instead of filtering regular events.
create index concurrently if not exists events_outbox_delivery_lane_fresh
  on events (id)
  where published_at is null and next_attempt_at is null and (payload ->> 'pending') is distinct from 'true'
    and type = 'controller.feed';
