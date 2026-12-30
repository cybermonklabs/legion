-- Only the release that ships with this function calls it, so roll the image back past it first.
drop function if exists public.search_author_words(text, text, tsquery);
delete from public.schema_migrations where version = 20261230000616;
