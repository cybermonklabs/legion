-- Run by hand after 20261229080708 and 20261229080707 went down: their indexes use this function. An image rollback can leave the
-- function in place.
drop function if exists public.item_search_hashes(text[]);
delete from public.schema_migrations where version = 20261229080131;
