-- Run by hand outside a transaction; the repair remains correct without this performance index.
drop index concurrently if exists public.events_undelivered_copy;
