-- 20261217050530_index_upkeep.up.sql: the record of the server's index upkeep (indexupkeep), the
-- loop that rebuilds each HNSW index of each table its setting names and then runs one vacuum with
-- index cleanup of that table, and of each one-table cleanup vacuum another part of the server asks
-- it for (CleanupVacuum).
--
-- index_upkeep keeps, for each HNSW index of a named table, its OID, size, population (the
-- planner's estimate of the rows its predicate matches) and its table's update and delete counters
-- at its last rebuild or first sight, from which a rebuild falls due; whether a rebuild's leftover
-- (<index>_ccnew, <index>_ccold) is owed a drop; and the start, the instance's start time and the
-- backend (pid and backend_start, since a pid alone can be reused) of a rebuild whose end is not
-- decided, so a later pass decides it from the catalog when its process stopped.
--
-- index_upkeep_tables keeps, for each named table, whether the server owns its vacuum_index_cleanup
-- option, when its current cycle became due and what last held it, when that cycle passed its
-- deadline (so the pass logs the failure once, also across restarts) and how many cycles in a row
-- passed theirs, the indexes the cycle rebuilt, whether its builds fall back to serial, and the
-- start, instance start and backend of a cleanup vacuum whose end is not decided, with the table's
-- vacuum_count and the freeze's count of its own vacuums of the table at that start, from which a
-- later pass tells a completed cleanup whose process stopped from a vacuum the freeze made; and the
-- last progress sample of that cleanup.
--
-- index_upkeep_runs keeps one row for each CleanupVacuum call, with what ended it from outside;
-- index_upkeep_cutoffs the removable cutoff of the last completed call on each table, as a full
-- transaction ID; index_upkeep_freeze_vacuums how many vacuums the freeze completed on each table,
-- by OID, so the freeze and the upkeep never compare spellings of a name; and index_upkeep_state
-- one row: the gauge's configuration and its health, and the operator's pause, which
-- `update public.index_upkeep_state set paused = true;` sets and `... set paused = false;` clears.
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
  leftover_owed boolean not null default false,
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
  cycle_overran_at timestamptz,
  -- A count of cycles in a row, a handful at most.
  -- squawk-ignore prefer-bigint-over-int
  cycle_overruns integer not null default 0 check (cycle_overruns >= 0),
  rebuilt text[] not null default '{}',
  last_rebuild_at timestamptz,
  build_mode text not null default 'parallel' check (build_mode in ('parallel', 'serial')),
  cleanup_started_at timestamptz,
  cleanup_instance_start timestamptz,
  -- The backend is pg_stat_activity.pid, which PostgreSQL keeps as integer.
  -- squawk-ignore prefer-bigint-over-int
  cleanup_backend integer,
  cleanup_backend_start timestamptz,
  cleanup_readings jsonb,
  cleanup_vacuum_count bigint,
  cleanup_freeze_vacuums bigint,
  cleanup_phase text,
  cleanup_index_scans bigint,
  cleanup_sampled_at timestamptz
);
create table public.index_upkeep_runs (
  id bigint generated always as identity primary key,
  table_name text not null,
  started_at timestamptz not null,
  instance_start timestamptz not null,
  -- The backend is pg_stat_activity.pid, which PostgreSQL keeps as integer.
  -- squawk-ignore prefer-bigint-over-int
  backend integer not null,
  backend_start timestamptz not null,
  readings jsonb not null,
  held jsonb,
  ended_at timestamptz,
  outcome text,
  took interval,
  error text
);
create index index_upkeep_runs_undecided on public.index_upkeep_runs (started_at) where ended_at is null;
create table public.index_upkeep_cutoffs (
  table_name text primary key,
  removable_cutoff numeric(20) not null,
  ended_at timestamptz not null,
  run bigint not null
);
create table public.index_upkeep_freeze_vacuums (
  relid oid primary key,
  vacuums bigint not null default 0,
  last_at timestamptz not null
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
