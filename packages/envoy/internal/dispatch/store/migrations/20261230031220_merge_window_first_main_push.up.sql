-- pgmigrate:non-transactional
create index concurrently if not exists merge_window_events_first_main_push
    on merge_window_events (repo, recorded_at)
    include (head, event_at)
    where source = 'github' and kind = 'main_push' and number = 0 and head <> '';
