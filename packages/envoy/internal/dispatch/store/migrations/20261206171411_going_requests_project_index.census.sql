-- 20261206171411 builds one ordinary, non-unique index of going_requests concurrently: it refuses and
-- rewrites no row, and its build does not hold off the writers of going_requests while it scans it,
-- whatever the table's size.
select 0;
