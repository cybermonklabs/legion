-- pgmigrate:non-transactional
-- Seek one owner's pending prefix without crossing a backlog in its other delivery lane.
create index concurrently if not exists events_outbox_delivery_lane_owner
  on events (coalesce(issue_key, artifact_id::text, project_key), (type = 'controller.feed'), id)
  where published_at is null and (payload ->> 'pending') is distinct from 'true';
