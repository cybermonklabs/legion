-- pgmigrate:non-transactional
-- 20261203145435_comments_artifact_created.up.sql
--
-- The index of one project document's comments in their list's order (dispatch://INFRA-7293):
-- GET /api/v2/artifacts/{id}/comments reads one page in SQL (internal/dispatch/api,
-- commentPageV2). The page's ids come from this index alone, oldest first and then by id, with
-- the page's limit and offset, so a deep offset passes index entries and reads no comment's row;
-- only the page's rows are read, by comments_pkey. The page's total is a count over the same
-- index. Before it, the list read every comment of the document and cut the page in Go: 10,000
-- rows for a page of 50 of a document with 10,000 comments. comments_artifact_id holds a
-- document's comments in no order, so it cannot give a page.
--
-- Built concurrently in its own non-transactional migration so ordinary reads and writes of
-- comments do not wait on the build and the pre-deploy census exempts it from its table-size limit
-- (store/README.md). A failed build leaves an INVALID index of this name, which the planner does
-- not use and the runner drops and builds again at the next boot.
create index concurrently if not exists comments_artifact_created
  on comments (artifact_id, created_at, id)
  where artifact_id is not null;
