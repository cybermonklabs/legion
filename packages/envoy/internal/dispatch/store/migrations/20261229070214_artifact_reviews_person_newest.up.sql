-- pgmigrate:non-transactional
-- 20261229070214_artifact_reviews_person_newest.up.sql: the index that a person's own reviews
-- (GET /api/v1/me/reviews) are read through, by the login as user_threads_login folds it, newest
-- first. The read orders by the time of each review's event, and created_at is that time: one
-- transaction writes both rows, and each takes its now().
--
-- The predicate is the read's own condition word for word (readMyReviews), so that the planner can
-- prove that the index serves it: a review with an ask is in the person's answers instead, and a
-- plan review or a parent's approval is no person's own.
--
-- It is a performance index: no constraint depends on it, and it refuses no write, because lower
-- and btrim raise no error and a login is an email address, far under an index row's size limit. So
-- an image rollback can leave it in place. A concurrent build holds off no ordinary read or write of
-- artifact_reviews. A failed build leaves an INVALID index of this name, which the runner drops and
-- builds again on the next attempt.
create index concurrently if not exists artifact_reviews_person_newest
    on artifact_reviews (user_threads_login(actor ->> 'id'), created_at desc, id desc)
    where ask_id is null and kind = 'person' and actor ->> 'kind' = 'user';
