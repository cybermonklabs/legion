-- Run by hand outside a transaction. The read that the index serves then takes longer.
drop index concurrently if exists comment_block_refs_to_on_purpose;
