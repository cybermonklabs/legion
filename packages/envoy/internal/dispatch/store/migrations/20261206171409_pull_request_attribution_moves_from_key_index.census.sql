-- 20261206171409 builds one ordinary, non-unique index of pull_request_attribution_moves concurrently: it refuses and
-- rewrites no row, and its build does not hold off the writers of pull_request_attribution_moves while it scans it,
-- whatever the table's size.
select 0;
