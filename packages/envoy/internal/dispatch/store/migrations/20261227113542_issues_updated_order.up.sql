-- pgmigrate:non-transactional
-- Read the next list page without sorting the earlier rows.
create index concurrently if not exists issues_updated_order
    on issues (updated_at, key collate "C");
