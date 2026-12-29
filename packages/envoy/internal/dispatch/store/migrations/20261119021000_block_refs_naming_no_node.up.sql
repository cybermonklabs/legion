-- pgmigrate:non-transactional
-- replaces: 20261119021000_block_refs_naming_no_node.up.sql sha256:85c2c6ea709d8f4feb22aa260efb5289d02011156f5664e87c3b3af01d166ae1
-- replaces: 20261119021000_block_refs_naming_no_node.up.sql sha256:57290ba6fd2941e7d2fab3b5c43b6c905a736337d951c65ccebe91373be26c72
-- Serves graphcensus.BlockRefRowsStatement, which walks block references with no node in key order.
create index concurrently if not exists block_refs_naming_no_node
    on block_refs (from_node, kind, to_kind, to_id)
    where node_kind is null and octet_length(from_node) <= 1024 and octet_length(to_id) <= 1024;
