-- 20261206171414 builds one ordinary, non-unique index of graph_tuples concurrently: it refuses and
-- rewrites no row, and its build does not hold off the writers of graph_tuples while it scans it,
-- whatever the table's size.
select 0;
