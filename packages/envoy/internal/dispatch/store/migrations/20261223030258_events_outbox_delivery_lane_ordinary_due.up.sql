-- pgmigrate:non-transactional
-- Seek due ordinary events even when most backed-off events are controller feeds.
create index concurrently if not exists events_outbox_delivery_lane_ordinary_due
  on events (next_attempt_at, id)
  where published_at is null and next_attempt_at is not null and (payload ->> 'pending') is distinct from 'true'
    and type <> 'controller.feed';
