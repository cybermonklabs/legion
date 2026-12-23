-- pgmigrate:non-transactional
-- Seek either delivery lane without walking the other one's pending rows. Keep the old indexes
-- for Dispatch processes that still use the unpartitioned batch during rollout.
create index concurrently if not exists events_outbox_delivery_lane_due
  on events ((type = 'controller.feed'), next_attempt_at, id)
  where published_at is null and (payload ->> 'pending') is distinct from 'true';
