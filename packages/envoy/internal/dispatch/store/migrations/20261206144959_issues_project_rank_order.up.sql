-- pgmigrate:non-transactional
-- Read one project's board-order page through an equality on the leading index column.
-- Keep issues_project_rank for existing readers; this index also orders creation-time and key ties.
create index concurrently if not exists issues_project_rank_order
    on issues (project_key, rank, created_at, key);
