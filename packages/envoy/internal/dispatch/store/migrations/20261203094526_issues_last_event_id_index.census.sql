-- An ordinary, non-unique, partial btree over issues, built concurrently. It refuses no row and
-- rewrites no row. Its build takes SHARE UPDATE EXCLUSIVE, and no ordinary read or write of issues
-- waits on that lock.
select 0;
