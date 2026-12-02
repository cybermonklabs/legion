-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the probe of the reserved nodes in the references reads (refs' visibleReservedWhere)
-- then reads graph_nodes' primary key again for each end of each link they read.
drop index concurrently if exists graph_nodes_reserved;
