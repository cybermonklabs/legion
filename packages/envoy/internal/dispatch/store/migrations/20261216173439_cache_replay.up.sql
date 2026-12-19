-- 20261216173439_cache_replay.up.sql — the postmaster start the cache replay last loaded the
-- hot relations for.
--
-- The cache replay (store.RunCacheReplay) loads the vector and keyword indexes and the hot tables'
-- primary keys again once the database's postmaster start is other than the one this row records,
-- and records the start once the whole list is loaded. Every server process of every
-- build reads it, under one lease, so a start is replayed once whichever process replays it, and a
-- replay that stops before its end records nothing, so the next holder of the lease replays it.
--
-- One row at most: one is the primary key and can only be true.
--
-- A new table, which no statement of the release before reads or writes: what a rolling update
-- requires of a migration (internal/dispatch/store/README.md, "Rolling releases"). It takes no
-- lock on an existing table.
create table cache_replay (
  one boolean primary key default true check (one),
  postmaster_start timestamptz not null,
  replayed_at timestamptz not null default now()
);
