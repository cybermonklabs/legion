-- Run by hand outside a transaction; the repair remains correct without this performance index.
drop index concurrently if exists public.outbox_role_undelivered_notes_message;
