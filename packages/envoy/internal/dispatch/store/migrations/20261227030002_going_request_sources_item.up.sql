-- pgmigrate:non-transactional
-- A changed item must find the requests that used it without scanning the sources of other requests.
create index concurrently if not exists going_request_sources_item
    on public.going_request_sources (kind, item_id);
