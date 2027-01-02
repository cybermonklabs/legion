-- 20270102060001_drop_issues_search_term_queue_trigger.up.sql: a write of an issue calls no function for the older count of words.
--
-- Five files take one trigger each, because a file that stops the reads of a busy table locks no other table.
-- 20270102060006 and 20270102060007 then drop the three tables. The order is free: since 20270101032000 the functions do
-- nothing, so no write of an item names the tables.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '1s';

drop trigger if exists issues_search_term_queue on public.issues;
-- squawk-ignore ban-drop-function
drop function if exists public.issues_search_term_queue();
