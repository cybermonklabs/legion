-- pgmigrate:non-transactional
-- 20270102120432_asks_declined_by.up.sql
--
-- The index that a person's own declines are found through in GET /api/v2/answers, by the login of the
-- person who declined as user_threads_login folds it. Without it the read goes through every row of asks.
--
-- The predicate repeats the read's own conditions, so that the planner can prove that the index holds each
-- row the read wants. A decline is final, so a row enters the index once.
--
-- The tables' owner searches the index by login. Under the row policies a condition on user_threads_login
-- may not run ahead of the policy, so a request reads the whole index, which holds declines alone, and
-- compares the login after the policy.
--
-- It is a performance index: no constraint depends on it, and it refuses no write, because lower and btrim
-- raise no error and a login is far under an index row's size limit. So an image rollback can leave it in
-- place. Its build waits for no ordinary read or write of asks. A failed build leaves an INVALID index of
-- this name, which the next attempt drops and builds again.
create index concurrently if not exists asks_declined_by
    on public.asks (public.user_threads_login(resolution -> 'actor' ->> 'id'))
    where resolution ->> 'kind' = 'declined' and resolution -> 'actor' ->> 'kind' = 'user';
