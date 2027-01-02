-- 20270102060005_drop_messages_search_term_queue_trigger.up.sql: a write of a message calls no function for the older count of words.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '1s';

drop trigger if exists messages_search_term_queue on public.messages;
-- squawk-ignore ban-drop-function
drop function if exists public.messages_search_term_queue();
