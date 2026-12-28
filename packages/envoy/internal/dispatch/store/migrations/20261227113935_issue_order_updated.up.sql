-- pgmigrate:non-transactional
-- Read the next list page without sorting the earlier rows.
create index concurrently if not exists issue_order_updated
    on issue_resolved ((coalesce(priority, 4)), updated_at desc, issue_key collate "C" desc);
