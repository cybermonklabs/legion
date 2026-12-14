-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the set of hidden nodes of a search at a past time then reads every graph_nodes row of
-- its kind again.
drop index concurrently if exists graph_nodes_hidden;
