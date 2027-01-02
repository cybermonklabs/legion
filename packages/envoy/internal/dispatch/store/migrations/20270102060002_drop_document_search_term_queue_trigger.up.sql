-- 20270102060002_drop_document_search_term_queue_trigger.up.sql: a write of a document calls no function for the older count of words.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '1s';

drop trigger if exists document_search_term_queue on public.document_search;
-- squawk-ignore ban-drop-function
drop function if exists public.document_search_term_queue();
