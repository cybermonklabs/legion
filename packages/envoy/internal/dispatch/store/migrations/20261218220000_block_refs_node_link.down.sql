-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. No DDL depends on this index, so it can be dropped on its own.
-- With it gone, graph_edges' tuple arm (20261218220100) - whose probe tests to_id through an
-- expression no index can key - falls back to block_refs_node_address, and refs.ReferencedByCount's
-- statement reads graph_edges too, so it changes the same way.
drop index concurrently if exists block_refs_node_link;
