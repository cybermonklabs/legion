-- 20261128154633_delivery_pull_requests_trailer_keys.census.sql
--
-- The migration adds two nullable columns with no default and a `boolean not null default false`
-- column, whose constant default every existing row takes, and replaces one partial index: it
-- refuses no existing row and rewrites none.
select 0;
