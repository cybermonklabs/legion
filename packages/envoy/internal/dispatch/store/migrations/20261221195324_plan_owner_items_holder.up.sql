-- pgmigrate:non-transactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS plan_owner_items_current_holder
    ON plan_owner_items (holder_session, issue_key)
    WHERE archived_at IS NULL AND holder_session <> '';
