-- Roll the image back past the release that introduced this table before dropping it.
drop table if exists public.search_builtin_ranking;
