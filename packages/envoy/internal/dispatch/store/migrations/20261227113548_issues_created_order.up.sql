-- pgmigrate:non-transactional
-- Read the next list page without sorting the earlier rows.
create index concurrently if not exists issues_created_order
    on issues (created_at, key collate "C");
