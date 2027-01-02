set local lock_timeout = '1s';
alter table public.pull_request_heads
    drop column file_counts,
    drop column file_counts_head_sha,
    drop column file_counts_base_ref,
    drop column file_counts_read_at,
    drop column pull_created_at,
    drop column size_read_tried_at;
