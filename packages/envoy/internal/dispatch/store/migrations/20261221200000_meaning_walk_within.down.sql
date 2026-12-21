-- 20261221200000_meaning_walk_within.down.sql
--
-- Drops the meaning walks' gate. Only the release that ships with it calls it, so roll the image back
-- past that release first.
drop function if exists public.meaning_walk_within(text, timestamptz, integer);
