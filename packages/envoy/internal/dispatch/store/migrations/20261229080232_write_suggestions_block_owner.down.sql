-- Run by hand outside a transaction. Without this index the propagation can scan unrelated rows.
drop index concurrently if exists public.write_suggestions_block_owner;
