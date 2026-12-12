-- An ordinary, non-unique btree over issues with no predicate, built concurrently. It refuses no
-- row and rewrites no row. Its build takes SHARE UPDATE EXCLUSIVE, whatever the table's size, and
-- no ordinary read or write of issues waits on that lock. Its expression reads status, which
-- exists already, and answers every row a value (null for a status outside the lifecycle), so no
-- row can fail it, and every other column that it indexes exists already: this census counts
-- nothing.
select 0;
