-- pgmigrate:non-transactional
-- The index that a person's own declines (GET /api/v2/answers) are found through, by the login of
-- the person who declined as user_threads_login folds it.
--
-- The predicate is the read's own condition (asks.DeclinedBy), so that the planner can prove that the
-- index serves it. A decline is final, so a row enters the index once.
--
-- It is a performance index: no constraint depends on it, and it refuses no write, because lower and
-- btrim raise no error and a login is far under an index row's size limit. So an image rollback can
-- leave it in place. A concurrent build holds off no ordinary read or write of asks. A failed build
-- leaves an INVALID index of this name, which the runner drops and builds again on the next attempt.
create index concurrently if not exists asks_declined_by
    on asks (user_threads_login(resolution -> 'actor' ->> 'id'))
    where resolution ->> 'kind' = 'declined' and resolution -> 'actor' ->> 'kind' = 'user';
