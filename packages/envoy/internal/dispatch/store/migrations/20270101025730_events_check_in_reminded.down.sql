-- Run by hand outside a transaction, after rolling back the server that reads check-in reminders.
drop index concurrently if exists public.events_check_in_reminded;
