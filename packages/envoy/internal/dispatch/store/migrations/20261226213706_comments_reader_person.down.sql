-- Run by hand outside a transaction. Without the index the same look scans public.comments.
drop index concurrently if exists public.comments_reader_person;
