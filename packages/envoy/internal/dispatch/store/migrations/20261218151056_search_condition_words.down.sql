-- 20261218151056_search_condition_words.down.sql
--
-- Drops the words function. Only the release that ships with it calls it, so roll the image back
-- past that release first.
drop function if exists public.search_condition_words(tsquery, integer, interval);
