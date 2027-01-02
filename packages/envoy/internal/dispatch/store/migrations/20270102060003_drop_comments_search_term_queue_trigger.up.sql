-- 20270102060003_drop_comments_search_term_queue_trigger.up.sql: a write of a comment calls no function for the older count of words.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '1s';

drop trigger if exists comments_search_term_queue on public.comments;
-- squawk-ignore ban-drop-function
drop function if exists public.comments_search_term_queue();
