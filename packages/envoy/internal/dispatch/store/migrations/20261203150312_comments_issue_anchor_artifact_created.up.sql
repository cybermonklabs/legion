-- pgmigrate:non-transactional
-- 20261203150312_comments_issue_anchor_artifact_created.up.sql
--
-- The index of an issue's comments anchored in one of its documents, in their list's order
-- (dispatch://INFRA-7293, the architect's D6): GET /api/v2/issues/{key}/comments?artifact=
-- <document id> reads one page in SQL (internal/dispatch/api, commentPageV2). The page's ids come
-- from this index alone, oldest first and then by id, with the page's limit and offset, so a deep
-- offset passes index entries and reads no comment's row; only the page's rows are read, by
-- comments_pkey. The page's total is a count over the same index. Its second column is
-- comments.anchor_artifact_id (20261203150208), the anchor's artifact_id kept as a column, since
-- an index over the expression anchor->>'artifact_id' gives no index-only scan (that migration's
-- comment has the measurement). Before it, the list read every comment of the issue and cut the
-- page in Go.
--
-- Built concurrently in its own non-transactional migration so ordinary reads and writes of
-- comments do not wait on the build and the pre-deploy census exempts it from its table-size limit
-- (store/README.md). It is built before the boot's fill writes the column
-- (store.FillCommentAnchorArtifacts), so the build reads the rows the trigger has kept and the
-- fill's updates add the rest. A failed build leaves an INVALID index of this name, which the
-- planner does not use and the runner drops and builds again at the next boot.
create index concurrently if not exists comments_issue_anchor_artifact_created
  on comments (issue_key, anchor_artifact_id, created_at, id)
  where issue_key is not null and anchor_artifact_id is not null;
