set local lock_timeout = '1s';
alter table public.delivery_pull_requests
    drop column changed_files,
    drop column size_read_tried_at;
