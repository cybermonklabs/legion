-- Only the release that ships with these functions calls them, so roll the image back past it first.
drop function if exists public.dispatch_search_coverage_viewer_upkeep(text, text[]);
drop function if exists public.dispatch_search_coverage_viewer_kept(text);
delete from public.schema_migrations where version = 20261230185035;
