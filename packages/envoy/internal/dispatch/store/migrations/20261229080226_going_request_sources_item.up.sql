-- A changed item must find the requests that used it without scanning the sources of other requests.
--
-- The build holds back each write to the table, for a moment: production had no row there on 30 December 2026.
-- A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index going_request_sources_item
    on public.going_request_sources (kind, item_id);
