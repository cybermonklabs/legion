-- pgmigrate:non-transactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS plan_owner_items_block_history
    ON plan_owner_items (issue_key, block_id);
