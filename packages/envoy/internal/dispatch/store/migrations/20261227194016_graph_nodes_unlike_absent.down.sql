-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the node loaders then read the store's rows of their lists through graph_nodes' primary
-- key, with the same answer.
drop index concurrently if exists graph_nodes_unlike_absent;
