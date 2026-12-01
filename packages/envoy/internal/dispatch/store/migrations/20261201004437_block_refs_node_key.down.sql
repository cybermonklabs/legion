-- Run by hand, outside a transaction: no runner applies a rollback script. Nothing depends on
-- this index, and block_refs_node_link still keys the same columns.
drop index concurrently if exists block_refs_node_key;
