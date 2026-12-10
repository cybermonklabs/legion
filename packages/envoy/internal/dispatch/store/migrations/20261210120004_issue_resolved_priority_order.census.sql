-- An ordinary, non-unique btree over issue_resolved with no predicate, built concurrently. It
-- refuses no row and rewrites no row; its build takes SHARE UPDATE EXCLUSIVE, which no ordinary
-- read or write of issue_resolved waits on, and every column and expression it reads exists and
-- answers every row a value: this census counts nothing.
select 0;
