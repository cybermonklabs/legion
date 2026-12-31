-- Only the release that ships with this function calls it, so roll the image back past it first.
drop function if exists public.search_project_words(tsquery, text[], boolean, integer, interval);
delete from public.schema_migrations where version = 20261231140000;
