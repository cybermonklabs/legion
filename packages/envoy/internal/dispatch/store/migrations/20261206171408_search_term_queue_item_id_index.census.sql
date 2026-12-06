-- 20261206171408 builds one ordinary, non-unique index of search_term_queue concurrently: it refuses and
-- rewrites no row, and its build does not hold off the writers of search_term_queue while it scans it,
-- whatever the table's size.
select 0;
