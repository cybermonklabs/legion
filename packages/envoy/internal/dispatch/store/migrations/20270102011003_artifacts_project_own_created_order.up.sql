-- pgmigrate:non-transactional
-- 20270102011003_artifacts_project_own_created_order.up.sql
--
-- The index behind a page of the documents, files and images that one project holds itself, in the order in
-- which they were made (GET /api/v2/artifacts?project=&issue=none and GET /api/v2/projects/{key}/artifacts
-- with the same filter): an equality on project_key, then created_at and id, as in
-- artifacts_project_created_order (20270102011001), of the artifacts that no issue and no conversation holds.
--
-- A project holds few artifacts itself and its issues hold many. The planner does not know that the two are
-- linked, so without this index it takes artifacts_project_created_order for such a page and reads the
-- artifacts of the issues on the way: about 8,000 of them for a page of 20, in a project whose issues hold 20,000
-- and which holds 54 itself. artifacts_project_documents has the same rows without the order.
--
-- Built `concurrently`, and owed on a large table, for the reasons that 20270102011001 gives.
create index concurrently if not exists artifacts_project_own_created_order
    on artifacts (project_key, created_at, id) where issue_key is null and session_id is null;
