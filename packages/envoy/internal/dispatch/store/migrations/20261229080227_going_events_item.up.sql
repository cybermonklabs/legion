-- A changed item must find its retained event copies without scanning events that name other items.
set local lock_timeout = '500ms';
create index going_events_item
    on public.going_events ((data ->> 'kind'), (data ->> 'id')) where name = 'item';
