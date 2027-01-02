-- Run by hand outside a transaction. Without this index each search at a past time reads the whole queue of repairs.
drop index concurrently if exists public.meaning_vectors_owner_repairs_owner_idx;
