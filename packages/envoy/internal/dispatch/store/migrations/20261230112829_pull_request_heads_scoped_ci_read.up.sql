-- Scoped whole CI reads, one per repository: a jsonb object keyed by the lowercased repository,
-- each entry carrying its head, its own request count and, once answered, the webhook watermark
-- that the automatic read covered.
set local lock_timeout = '3s';
alter table pull_request_heads
    add column ci_read_whole_scoped jsonb,
    add column ci_fork_repair jsonb;
