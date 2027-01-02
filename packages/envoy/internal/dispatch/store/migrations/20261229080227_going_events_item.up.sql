-- A changed item must find its retained event copies without scanning events that name other items.
--
-- The build holds back each write to the table, for a moment: production had no row there on 30 December 2026.
-- A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index going_events_item
    on public.going_events ((data ->> 'kind'), (data ->> 'id')) where name = 'item';
