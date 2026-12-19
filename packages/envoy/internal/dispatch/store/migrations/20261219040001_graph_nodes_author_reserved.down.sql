-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the term picker's read of the nodes reserved for their author then scans graph_nodes.
drop index concurrently if exists graph_nodes_author_reserved;
