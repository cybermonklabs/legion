-- 20261208100000 creates object_nodes_owed, which is new and holds no row, and adds a function and
-- a trigger on each of issues and artifacts, which run only on later inserts and write at most one
-- queue row each: it reads no row, refuses none and rewrites none. The rows that stand before it,
-- with document addresses bounded to 1,024 bytes, are queued by 20261208100001.
select 0;
