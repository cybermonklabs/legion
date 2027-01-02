-- 20261229081258_search_texts_nearest.down.sql
--
-- A server that searches at a past time through the function answers no such search without it: put
-- a release before it back first. The last statement deletes the migration's version row, so the
-- next upgrade makes the function again.
drop function public.search_texts_nearest(text, text, timestamptz, text, vector);
delete from schema_migrations where version = 20261229081258;
