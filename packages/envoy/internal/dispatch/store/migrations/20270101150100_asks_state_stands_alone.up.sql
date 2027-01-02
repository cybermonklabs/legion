-- 20270101150100_asks_state_stands_alone.up.sql - a question can be answered or resolved while its row has no answer
-- and no resolution.
--
-- graph_tuples states both, and the view ask_answers reads them there. A server that no longer repeats them in the row
-- changes the state alone, which these two checks refuse. asks_state_check stays. A server of the release before still
-- writes all three columns, and a row without these checks takes that too.
--
-- alter table takes ACCESS EXCLUSIVE on asks, for a change of the catalog alone. Every read of the questions queues behind
-- the wait for it, so the wait ends after 1.5 s and the runner tries again. The limit exceeds deadlock_timeout, 1 s by
-- default, because only then does PostgreSQL cancel a routine autovacuum of the table that holds the lock back.
--
-- It has no down file, because the rows of the newer server break both checks. A return to the release before needs none.
set local lock_timeout = '1500ms';

alter table public.asks
  -- squawk-ignore ban-drop-constraint
  drop constraint asks_answer_state_check,
  -- squawk-ignore ban-drop-constraint
  drop constraint asks_resolution_state_check;
