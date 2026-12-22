-- 0082_answers_by_person.up.sql
-- replaces: 0082_answers_by_person.up.sql sha256:21d3bd404ac17e0151e50664b4786cacdd2eeca1779604658bc480105e35f143
-- GET /api/v1/me/answers lists one person's answers (ask.answered events they are the actor
-- of) and their replies on asks (ask-thread comments they wrote), newest first. Each index
-- predicate is implied by the query's own, so the planner can use these partial indexes; the
-- query's further check that the actor is the answer's user filters the index's rows, since the
-- planner cannot prove that column-to-column equality from an index predicate.
--
-- replaces: 0082_answers_by_person.up.sql sha256:40aba674e3fc7d1c91bdefdbad0cd9db43cfbfffb970881f912930b0d973d992
-- Building the partial indexes takes `SHARE` on `events` and `comments`.
-- The migration refuses and rewrites no row.
create index events_ask_answered_by_user
  on events ((actor->>'id'), created_at desc, id desc)
  where type = 'ask.answered' and actor->>'kind' = 'user';
create index comments_ask_replies_by_user
  on comments ((author->>'id'), created_at desc, id desc)
  where ask_id is not null and author->>'kind' = 'user';
