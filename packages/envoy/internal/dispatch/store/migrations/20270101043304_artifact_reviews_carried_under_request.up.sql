-- pgmigrate:non-transactional
-- The index that the approvals of a person which Dispatch carried to a later version under a request
-- for approval (GET /api/v2/answers) are found through, by the login as user_threads_login folds it.
--
-- The predicate is the read's own condition (carriedUnderARequestBy), so that the planner can prove
-- that the index serves it. An approval that the person gave through a request is among their answers,
-- and one without a request is in artifact_reviews_person_newest.
--
-- It is a performance index: no constraint depends on it, and it refuses no write, because lower and
-- btrim raise no error and a login is far under an index row's size limit. So an image rollback can
-- leave it in place. A concurrent build holds off no ordinary read or write of artifact_reviews. A
-- failed build leaves an INVALID index of this name, which the runner drops and builds again on the
-- next attempt.
create index concurrently if not exists artifact_reviews_carried_under_request
    on artifact_reviews (user_threads_login(actor ->> 'id'))
    where ask_id is not null and carries_version is not null and kind = 'person' and actor ->> 'kind' = 'user';
