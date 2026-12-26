-- Run by hand outside a transaction. Without the index each first use scans public.write_suggestions.
drop index concurrently if exists public.write_suggestions_session;
