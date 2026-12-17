-- 20261217050530_index_upkeep.up.sql: the record of the server's index upkeep (indexupkeep), the
-- loop that rebuilds each HNSW index of each table its setting names and then runs one vacuum with
-- index cleanup of that table.
--
-- index_upkeep keeps, for each HNSW index of a named table, its OID, size, population (the
-- planner's estimate of the rows its predicate matches) and its table's update and delete counters
-- at its last rebuild or first sight, from which a rebuild falls due; the start and the instance's
-- start time of a rebuild whose end is not decided, so a later pass decides it from the catalog
-- when its process stopped; and the backend (pid and backend_start, since a pid alone can be
-- reused) of its last rebuild, which stays after that rebuild's end is decided: a lock watch can
-- tell the server of a backend it cancelled after that backend's own process has already recorded
-- the cancel, and the backend is how that give-way finds the cycle it held (indexupkeep.GiveWays).
--
-- index_upkeep_tables keeps, for each named table, whether the server owns its vacuum_index_cleanup
-- option, when its current cycle became due and what last held it, the indexes the cycle rebuilt,
-- and the start and instance start of a cleanup vacuum whose end is not decided, with the table's
-- vacuum_count at that start, from which a later pass finds a cleanup whose process stopped
-- completed once the count has risen; the backend of its last cleanup, which stays after that
-- cleanup's end as a rebuild's does; and the last progress sample of that cleanup.
--
-- index_upkeep_state keeps one row: the gauge's configuration and its health, and the operator's
-- pause, which `update public.index_upkeep_state set paused = true;` sets and
-- `... set paused = false;` clears.
--
-- It only creates tables and inserts their one state row, so it takes no lock on an existing table
-- and is safe while the release before still serves the same database, which reads none of them.
create table public.index_upkeep (
  index_name text primary key,
  table_name text not null,
  index_oid oid not null,
  size_bytes bigint not null,
  population double precision not null,
  tup_upd bigint not null,
  tup_del bigint not null,
  due_now boolean not null default false,
  baseline_at timestamptz not null,
  rebuild_started_at timestamptz,
  rebuild_instance_start timestamptz,
  -- The backend is pg_stat_activity.pid, which PostgreSQL keeps as integer.
  -- squawk-ignore prefer-bigint-over-int
  rebuild_backend integer,
  rebuild_backend_start timestamptz,
  -- max_parallel_maintenance_workers, an integer setting of at most 1024.
  -- squawk-ignore prefer-bigint-over-int
  rebuild_workers integer,
  rebuild_readings jsonb
);
create table public.index_upkeep_tables (
  table_name text primary key,
  option_owned boolean not null default false,
  first_seen_option_off boolean not null,
  cycle_due_at timestamptz,
  held jsonb,
  rebuilt text[] not null default '{}',
  last_rebuild_at timestamptz,
  cleanup_started_at timestamptz,
  cleanup_instance_start timestamptz,
  -- The backend is pg_stat_activity.pid, which PostgreSQL keeps as integer.
  -- squawk-ignore prefer-bigint-over-int
  cleanup_backend integer,
  cleanup_backend_start timestamptz,
  cleanup_readings jsonb,
  cleanup_vacuum_count bigint,
  cleanup_phase text,
  cleanup_index_scans bigint,
  cleanup_sampled_at timestamptz
);
create table public.index_upkeep_state (
  singleton boolean primary key default true check (singleton),
  gauge text not null default '',
  gauge_first_pass_at timestamptz,
  gauge_good_at timestamptz,
  gauge_error text,
  paused boolean not null default false
);
insert into public.index_upkeep_state default values;
