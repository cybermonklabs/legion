-- Run by hand outside a transaction, before rolling back past 20261206171414. Nothing of the release
-- before reads the index. Without it, graphstore's repair after a node fill reads graph_tuples whole to find the tuples from a filled item's blocks.
drop index concurrently if exists graph_tuples_from_block_owner;
