-- pgmigrate:non-transactional
-- 20261229070231_artifact_reviews_parent_owner.up.sql: the index that the parents' approvals in a
-- person's reviews (GET /api/v1/me/reviews) are read through.
--
-- Such an approval is listed for whoever holds its issue now, which no column of the review says,
-- so the read takes every row of this kind and looks up its document. The index holds that kind
-- alone, and with it the read visits no other review.
--
-- It is a performance index: no constraint depends on it, and an image rollback can leave it in
-- place. A concurrent build holds off no ordinary read or write of artifact_reviews. A failed build
-- leaves an INVALID index of this name, which the runner drops and builds again on the next attempt.
create index concurrently if not exists artifact_reviews_parent_owner
    on artifact_reviews (artifact_id)
    where kind = 'parent_owner';
