-- 20261226192602_refs_one_source_ask_catchup_cursor.up.sql
-- The independent cursor of the ask catch-up pass that revisits historical asks the preceding
-- one-source JSON prefilter could skip (quoted or backslash-escaped footnote labels in standalone
-- option or answer JSON) without resetting or reopening refs_one_source_seed_cursor.
--
-- This migration creates one table and writes its singleton row, reads no source table and takes
-- no existing table's lock; a preceding build neither reads nor advances it.
-- kept for one release: one-source-ref-repair
create table refs_one_source_ask_catchup_cursor (
  singleton boolean primary key default true check (singleton),
  after_id uuid,
  done_at timestamptz
);
insert into refs_one_source_ask_catchup_cursor (singleton) values (true);
