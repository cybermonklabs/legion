-- pgmigrate:non-transactional
-- Read a page in board order across projects without sorting every matching issue.
-- Build concurrently so ordinary issue reads and writes can continue during the build.
create index concurrently if not exists issues_rank_order
    on issues (rank, created_at, key);
