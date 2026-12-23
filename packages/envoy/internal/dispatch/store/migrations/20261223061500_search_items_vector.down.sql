-- 20261223061500_search_items_vector.down.sql
--
-- No build before this one calls these functions. Rolling back past this release first restores the
-- vector of every row this release wrote empty, since the release before reads each row's own vector.
drop function search_items_words(text, tsquery, integer, interval);
drop function search_items_vector(text, text, tsvector);
drop function search_items_chunked_vector(text, text);
