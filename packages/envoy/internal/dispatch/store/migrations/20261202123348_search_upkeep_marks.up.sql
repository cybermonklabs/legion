-- owner: search
-- 20261202123348_search_upkeep_marks.up.sql — the one table of marks of the writes the work after
-- the commit must take, and the index each reader of a source reads it by.
--
-- INFRA-7301 (cybermonklabs/legion, branch legion/INFRA-7301) creates the same table, with the
-- same statements, in its migration 20261202065012_search_upkeep_tables. The pull request that
-- merges second removes its own create, so the tree keeps one table and one index.
--
-- A mark names its source in source, and each source has one reader, which reads and deletes
-- only its own marks, through search_upkeep_marks_source (source, id), in id order. This change's
-- source is `keyword`: a write of a searchable item that appends no event marks the item, in the
-- write's own transaction, for the worker that keeps search_items from the event log, which would
-- otherwise never learn of it. A `keyword` mark names the item's kind in kind and its id in key,
-- as search_items keys it, and leaves items, title, spec_version and version_id null; xid and
-- written_at are the writing transaction's. Live rows stay near zero, since each mark is deleted
-- when its reader takes it, so vacuum runs after 10,000 dead rows whatever the table's size.
--
-- No foreign key, for 20261201082431's reason: a `references` makes the pre-deploy census size the
-- table it points at (internal/pgmigrate/touched.go), and a mark must not wait for, or be refused
-- by, the row it names.
--
-- It creates a table and an index on that table, and nothing else, so it locks no existing table
-- and commits in milliseconds.
create table public.search_upkeep_marks (
  id bigint generated always as identity primary key,
  xid xid8 not null default pg_current_xact_id(),
  written_at timestamptz not null default now(),
  source text,
  kind text,
  key text,
  items bigint,
  title text,
  -- spec_version holds an artifact_versions.number, an integer, and INFRA-7301's migration
  -- creates the column as int in the same statement.
  -- squawk-ignore prefer-bigint-over-int
  spec_version int,
  version_id uuid
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);
create index search_upkeep_marks_source on public.search_upkeep_marks (source, id);
