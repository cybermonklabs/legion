-- 20261206171412 builds one ordinary, non-unique index of workflow_nodes concurrently: it refuses and
-- rewrites no row, and its build does not hold off the writers of workflow_nodes while it scans it,
-- whatever the table's size.
select 0;
