-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and graph_edges' tuple arm and the count's then probe block_refs through
-- block_refs_to_source and block_refs_node_address again.
drop index concurrently if exists block_refs_node_link;
