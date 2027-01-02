-- The facts in graph_tuples hold the answer and the resolution of each question, and the view ask_answers reads them
-- there. Dispatch's owner agreed to this deletion: dispatch://INFRA-6722/ask/a3f3a043-6ec0-49f3-979e-ef17e5e32c70
--
-- alter table takes ACCESS EXCLUSIVE on asks, for a change of the catalog alone. Every read of the questions queues behind
-- the wait for it, so the wait ends after 1.5 s and the runner tries again. The limit exceeds deadlock_timeout, 1 s by
-- default, because only then does PostgreSQL cancel a routine autovacuum of the table that holds the lock back.
--
-- No .down.sql: nothing brings back what the columns held, and a return to the release before needs neither.
set local lock_timeout = '1500ms';
alter table public.asks
  -- legion-envoy-vX stopped using asks.answer.
  -- squawk-ignore ban-drop-column
  drop column answer,
  -- legion-envoy-vX stopped using asks.resolution.
  -- squawk-ignore ban-drop-column
  drop column resolution;
