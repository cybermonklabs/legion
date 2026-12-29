-- A changed item must find the requests that used it without scanning the sources of other requests.
set local lock_timeout = '500ms';
create index going_request_sources_item
    on public.going_request_sources (kind, item_id);
