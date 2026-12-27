-- Run by hand outside a transaction. Without the index the same look scans public.asks.
drop index concurrently if exists public.asks_reader_person;
