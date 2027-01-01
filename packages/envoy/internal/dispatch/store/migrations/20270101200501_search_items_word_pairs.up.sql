-- pgmigrate:non-transactional
-- Find the rows in which two common words stand side by side, for a search with a phrase.
--
-- The index starts with the project and the kind, as the index by words does, so a search in one project or of some
-- kinds reads no row of another. A search asks the catalog whether this index is valid and goes without it where it is
-- not, so nothing waits for its build. A worker builds the index again where it was dropped.
--
-- The condition is true for every row, and only the search for a phrase names it. Without it PostgreSQL would also read
-- this index for a statement that asks for a kind or a project and for no pair, in place of an index that fits better.
create index concurrently if not exists search_items_word_pairs
    on public.search_items using gin (project_key, kind, public.search_word_pairs(search))
    with (fastupdate = off)
    where (kind || '') is not null;
