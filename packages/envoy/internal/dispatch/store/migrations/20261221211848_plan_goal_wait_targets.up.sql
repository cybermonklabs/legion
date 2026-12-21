-- pgmigrate:non-transactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS plan_goal_wait_targets
    ON plan_owner_items ((waits_on->>'kind'), (waits_on->>'ref'))
    WHERE state = 'waiting' AND archived_at IS NULL;
