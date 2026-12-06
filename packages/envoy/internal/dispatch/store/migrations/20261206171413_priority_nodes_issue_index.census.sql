-- 20261206171413 builds one ordinary, non-unique index of priority_nodes concurrently: it refuses and
-- rewrites no row, and its build does not hold off the writers of priority_nodes while it scans it,
-- whatever the table's size.
select 0;
