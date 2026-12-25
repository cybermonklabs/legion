-- Drops the record of a boot on the built-in ranking. Only the release that ships with it reads it,
-- so roll the image back past that release first.
drop table if exists public.search_builtin_ranking;
