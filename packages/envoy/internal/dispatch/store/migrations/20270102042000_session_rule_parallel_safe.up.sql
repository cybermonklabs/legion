-- 20270102042000_session_rule_parallel_safe.up.sql: a statement that asks the session rule may use parallel workers.
--
-- PostgreSQL takes a function with no parallel word as unsafe, and then runs no part of a statement that names it in
-- parallel. The read of a search's condition by kind (searchConditionOfKindSQL) asks these three functions of each row that
-- its scan found, so the scan got no worker. Each of them only reads: no write, no temporary table, no sequence and no
-- setting, and neither does the one function that they call, dispatch_session_recorded, which is marked already.
--
-- create or replace function without the words parallel safe takes the mark away again, so a later migration that replaces
-- one of them has to repeat the words. TestTheReadOfOneKindOfAConditionMayTakeWorkers fails where it does not.
--
-- alter function changes the catalog row of the function alone and locks no table.
alter function public.user_threads_login(text) parallel safe;
alter function public.session_clause_visible(text, jsonb, boolean) parallel safe;
alter function public.session_content_visible(text, jsonb) parallel safe;
alter function public.session_addressed_visible(text, jsonb) parallel safe;
