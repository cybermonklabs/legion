-- Run by hand outside a transaction. A worker builds the index again while its release declares it.
drop index concurrently if exists public.search_items_word_pairs;
