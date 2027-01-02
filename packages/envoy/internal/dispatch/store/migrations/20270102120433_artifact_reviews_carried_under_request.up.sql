-- pgmigrate:non-transactional
-- 20270102120433_artifact_reviews_carried_under_request.up.sql
--
-- The index that GET /api/v2/answers finds a person's approvals through which Dispatch carried to a later
-- version under a request for approval that stayed open, by the login as user_threads_login folds it.
-- Without it the read goes through every row of artifact_reviews.
--
-- The predicate repeats the read's own conditions, so that the planner can prove that the index holds each
-- row the read wants. artifact_reviews_person_newest holds the reviews without a request, and a review that
-- the person gave as the answer of a request is found through person_answers.
--
-- The tables' owner searches the index by login. Under the row policies a condition on user_threads_login
-- may not run ahead of the policy, so a request reads the whole index, which holds carried approvals alone,
-- and compares the login after the policy.
--
-- It is a performance index: no constraint depends on it, and it refuses no write, because lower and btrim
-- raise no error and a login is far under an index row's size limit. So an image rollback can leave it in
-- place. Its build waits for no ordinary read or write of artifact_reviews. A failed build leaves an INVALID
-- index of this name, which the next attempt drops and builds again.
create index concurrently if not exists artifact_reviews_carried_under_request
    on public.artifact_reviews (public.user_threads_login(actor ->> 'id'))
    where ask_id is not null and carries_version is not null and kind = 'person' and actor ->> 'kind' = 'user';
