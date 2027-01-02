-- Run by hand outside a transaction. The reads that the index serves then take longer.
drop index concurrently if exists comment_block_refs_to_source;
