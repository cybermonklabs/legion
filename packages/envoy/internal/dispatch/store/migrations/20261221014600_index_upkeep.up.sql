-- 20261221014600_index_upkeep.up.sql: the record of the server's index upkeep (indexupkeep), the
-- loop that rebuilds each HNSW index of each table its setting names and then runs one vacuum with
-- index cleanup of that table.
--
-- index_upkeep keeps, for each HNSW index of a named table, its OID, size, population (the
-- planner's estimate of the rows its predicate matches) and its table's update and delete counters
-- at its last rebuild or first sight, from which a rebuild falls due; the start and the instance's
-- start time of a rebuild whose end is not decided, so a later pass decides it from the catalog
-- when its process stopped; the backend (pid and backend_start, since a pid alone can be
-- reused) of its last rebuild, which stays after that rebuild's end is decided: a lock watch can
-- tell the server of a backend it cancelled after that backend's own process has already recorded
-- the cancel, and the backend is how that give-way finds the cycle it held (indexupkeep.GiveWays);
-- and the horizon of its last completed rebuild that a process saw complete, or that a later pass
-- found completed with the index a pass saw it build, the snapshot xmin that rebuild read before its
-- REINDEX, with the file node the rebuild produced: the rebuilt index holds no entry of a row
-- version whose delete committed before that read, and a rewrite that keeps the OID (a plain
-- REINDEX, VACUUM FULL, CLUSTER) gives the index another file node and so no horizon
-- (store.IndexUpkeepCleanHorizon); and the duration of its last completed rebuild, the run its
-- process saw or, for one a later pass found, the time from its start to that pass, from which a
-- pass judges whether a want's rebuild leaves a due cycle time to finish.
--
-- index_upkeep_tables keeps, for each named table, whether the server owns its vacuum_index_cleanup
-- option, when its current cycle became due and what last held it, the indexes the cycle rebuilt,
-- and the start and instance start of a cleanup vacuum whose end is not decided, with the table's
-- vacuum_count at that start, from which a later pass finds a cleanup whose process stopped
-- completed once the count has risen; the backend of its last cleanup, which stays after that
-- cleanup's end as a rebuild's does; the last progress sample of that cleanup; when the end of
-- the table's last rebuild or cleanup was decided, from which, as from its own last rebuild, the
-- restart window of every other table's cycle runs, so time one table's statement held the key
-- counts for no other cycle's restart; the duration of its last completed cleanup, taken as a
-- rebuild's is, the other term of a cycle's remaining time; and when a server last named it
-- (named_at): every server process stamps it once a minute for each table its own setting names,
-- and a pass takes a recorded table as named by no server, resets its option and forgets it only
-- once that stamp is older than the settle (indexupkeep.NamedSettle), so a roll that changes the
-- setting runs servers of the old setting beside servers of the new without either undoing the
-- other.
--
-- index_upkeep_wants keeps one row for each transaction that wants a rebuild of a table's HNSW
-- indexes (store.WantIndexUpkeep): its transaction ID and time, and when a pass first held it behind
-- a due cycle under a cut, so that hold is logged once. A want's insert locks no row the
-- upkeep writes, so a caller's open transaction holds back no pass. A pass deletes the rows of a
-- table whose clean horizon has passed their transaction ID.
--
-- index_upkeep_state keeps one row: the gauge's configuration and its health; the operator's
-- pause, which `update public.index_upkeep_state set paused = true;` sets and
-- `... set paused = false;` clears; and whose turn it is when a want and a cycle's rebuild both
-- wait (cycle_turn, set when a wanted rebuild starts and cleared when a cycle's statement starts).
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
  rebuild_readings jsonb,
  rebuild_horizon xid8,
  rebuild_filenode oid,
  rebuild_seconds double precision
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
  cleanup_sampled_at timestamptz,
  statement_ended_at timestamptz,
  cleanup_seconds double precision,
  named_at timestamptz not null default now()
);
create table public.index_upkeep_wants (
  table_name text not null,
  wanted_xid xid8 not null,
  wanted_at timestamptz not null,
  held_at timestamptz,
  primary key (table_name, wanted_xid)
);
create table public.index_upkeep_state (
  singleton boolean primary key default true check (singleton),
  gauge text not null default '',
  gauge_first_pass_at timestamptz,
  gauge_good_at timestamptz,
  gauge_error text,
  paused boolean not null default false,
  cycle_turn boolean not null default false
);
insert into public.index_upkeep_state default values;
