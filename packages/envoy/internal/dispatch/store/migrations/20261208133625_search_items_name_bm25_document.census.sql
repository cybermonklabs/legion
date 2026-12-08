-- An ordinary, non-unique, partial bm25 index over the names of search_items' documents, built
-- concurrently. It refuses no row and rewrites none, and its build holds no ordinary read or write
-- of the table off while it scans: it takes SHARE UPDATE EXCLUSIVE, whatever the table's size.
-- Every column it indexes already exists, so this census counts nothing.
select 0;
