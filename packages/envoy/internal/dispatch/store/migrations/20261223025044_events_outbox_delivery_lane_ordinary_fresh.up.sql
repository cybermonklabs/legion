-- pgmigrate:non-transactional
-- Ordinary events seek their own prefix even if fresh controller feeds fill the table.
create index concurrently if not exists events_outbox_delivery_lane_ordinary_fresh
  on events (id)
  where published_at is null and next_attempt_at is null and (payload ->> 'pending') is distinct from 'true'
    and type <> 'controller.feed';
