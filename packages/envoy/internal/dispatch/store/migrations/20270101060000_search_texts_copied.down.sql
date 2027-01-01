-- 20270101060000_search_texts_copied.down.sql
--
-- A server that searches at a past time through the function answers no such search without it: put
-- a release before it back first. The last statement deletes the migration's version row, so the
-- next upgrade makes the function again.
drop function public.search_texts_copied(text, text, timestamptz, text, vector, bigint);
delete from schema_migrations where version = 20270101060000;
