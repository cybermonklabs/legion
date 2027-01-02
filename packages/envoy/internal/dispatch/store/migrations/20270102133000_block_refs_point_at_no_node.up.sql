-- 20270102133000_block_refs_point_at_no_node.up.sql: block_refs lets go of graph_nodes before it is dropped.
--
-- The drop of a table also locks each table that its foreign keys name. Two busy tables are seldom free together, so this
-- file takes graph_nodes, and the one that drops block_refs takes artifacts.
set local lock_timeout = '500ms';
lock table public.graph_nodes in access exclusive mode;
lock table public.block_refs in access exclusive mode nowait;
-- The next files drop the table, and nothing reads it.
alter table public.block_refs drop constraint block_refs_node;
