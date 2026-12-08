-- Two new empty registration tables, or nothing where their migrations already created them:
-- no read of server_processes, no backfill from either unused column, nothing refused or rewritten.
select 0;
