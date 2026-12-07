-- An ordinary, non-unique, partial btree over issues, built concurrently. It refuses no row and
-- rewrites no row. Its build takes SHARE UPDATE EXCLUSIVE, whatever the table's size, and no
-- ordinary read or write of issues waits on that lock. The column it tests is 20261207024205's,
-- which ships in the same release; the census reads no column, so it counts nothing.
select 0;
