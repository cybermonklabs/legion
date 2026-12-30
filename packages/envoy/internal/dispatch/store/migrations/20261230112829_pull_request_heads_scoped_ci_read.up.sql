-- A scoped whole CI read carries its repository, head and request generation.
-- Once answered, it keeps the webhook watermark that the automatic read covered.
set local lock_timeout = '3s';
alter table pull_request_heads
    add column ci_read_whole_scoped jsonb,
    add column ci_fork_repair jsonb;
