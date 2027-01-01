-- pgmigrate:non-transactional
-- Find the rows in which two common words stand side by side, for a search with a phrase.
--
-- The index starts with the project and the kind, as the index by words does, so a search in one project or of some
-- kinds reads no row of another. A search asks the catalog whether this index is valid and goes without it where it is
-- not, so nothing waits for its build, and it can be dropped at any time.
create index concurrently if not exists search_items_word_pairs
    on public.search_items using gin (project_key, kind, public.search_word_pairs(search))
    with (fastupdate = off);
