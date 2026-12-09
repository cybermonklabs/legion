-- 20261208100001 writes only object_nodes_owed, which 20261208100000 of the same release creates
-- and which holds no row at deploy; it refuses and rewrites no existing row. The rows it inserts
-- are the keys of the issues and documents within the store's 1,024-byte address bound that the
-- object pass owes a test, not a rewrite, and a non-zero count would refuse every deploy over a
-- store that holds an issue.
select 0;
