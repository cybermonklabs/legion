-- 20270102060004_drop_asks_search_term_queue_trigger.up.sql: a write of a question calls no function for the older count of words.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '1s';

drop trigger if exists asks_search_term_queue on public.asks;
-- squawk-ignore ban-drop-function
drop function if exists public.asks_search_term_queue();
