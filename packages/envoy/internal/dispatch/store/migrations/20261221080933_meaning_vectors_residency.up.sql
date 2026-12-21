-- Which meaning vector partitions a prewarm pass has read into shared buffers
-- (api.MeaningVectorResidency). A search walks a partition's graph only where a row here names the
-- partition's and the graph's current files, under the epoch of the server's current start.
-- Both tables are unlogged because PostgreSQL empties them as it empties shared buffers: crash
-- recovery truncates every unlogged table, and a backend's crash restarts the server's processes
-- without a new pg_postmaster_start_time(). A clean restart keeps their rows, and the start time
-- the epoch holds then no longer matches, so no row of it counts. No release before this one reads
-- or writes either table.
set local lock_timeout = '500ms';

-- The one epoch of the server's current start: the first pass after a start replaces it.
create unlogged table meaning_vectors_residency_epochs (
  singleton boolean primary key default true check (singleton),
  epoch uuid not null,
  server_started timestamptz not null
);

-- A partition a pass read, the files it read, and the epoch it read them in.
create unlogged table meaning_vectors_residency (
  partition_oid oid primary key,
  partition_filenode oid not null,
  graph_oid oid not null,
  graph_filenode oid not null,
  epoch uuid not null,
  read_at timestamptz not null
);
