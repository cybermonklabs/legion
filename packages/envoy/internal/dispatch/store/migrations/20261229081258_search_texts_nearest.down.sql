-- 20261229081258_search_texts_nearest.down.sql
--
-- A server that searches at a past time through the function answers no such search without it: put
-- a release before it back first.
drop function public.search_texts_nearest(text, text, timestamptz, text, vector);
