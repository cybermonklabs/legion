alter table public.pull_request_heads
    drop column commit_list_read,
    drop column incomplete_read_id;
