-- pgmigrate:non-transactional
-- Read the next list page without sorting the earlier rows.
create index concurrently if not exists issue_order_level
    on issue_resolved ((coalesce(priority, 4)), rank, created_at, issue_key collate "C");
