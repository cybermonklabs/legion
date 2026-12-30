-- Run by hand outside a transaction. Without this index the propagation can scan unrelated rows.
drop index concurrently if exists public.graph_tuples_block_owner_key;
