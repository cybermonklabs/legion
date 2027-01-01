-- Run by hand outside a transaction, after rolling back the server that reads check-in reminders.
-- While the migration's version row stands, a worker of a release that holds the migration builds
-- the index again within about a minute. The earlier release's overdue check then reports the
-- index until its row in index_build_declarations is deleted.
drop index concurrently if exists public.events_check_in_reminded;
