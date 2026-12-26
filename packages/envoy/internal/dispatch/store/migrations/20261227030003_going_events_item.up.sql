-- pgmigrate:non-transactional
-- A changed item must find its retained event copies without scanning events that name other items.
create index concurrently if not exists going_events_item
    on public.going_events ((data ->> 'kind'), (data ->> 'id')) where name = 'item';
