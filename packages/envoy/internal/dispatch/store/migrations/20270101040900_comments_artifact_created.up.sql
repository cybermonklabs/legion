-- pgmigrate:non-transactional
-- GET /api/v2/artifacts/{id}/comments counts one document's comments and pages them by time and id. With the three in
-- one index, the count and the walk to the page read the index alone on the table's pages that vacuum has marked
-- all-visible. comments_issue_created does the same for an issue's comments.
create index concurrently if not exists comments_artifact_created
    on public.comments (artifact_id, created_at, id) where artifact_id is not null;
