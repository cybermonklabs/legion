-- pgmigrate:non-transactional
-- 20270102011002_artifacts_issue_created_order.up.sql
--
-- The index behind a page of one issue's documents, files and images in the order in which they were made
-- (GET /api/v2/artifacts?issue= and GET /api/v2/issues/{key}/artifacts): an equality on issue_key, then
-- created_at and id, as in artifacts_project_created_order (20270102011001).
--
-- Built `concurrently`, and owed on a large table, for the reasons that 20270102011001 gives.
create index concurrently if not exists artifacts_issue_created_order
    on artifacts (issue_key, created_at, id) where issue_key is not null;
