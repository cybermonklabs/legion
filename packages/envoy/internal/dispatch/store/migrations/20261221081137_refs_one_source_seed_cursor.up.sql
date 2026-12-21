-- 20261221081137_refs_one_source_seed_cursor.up.sql
-- The cursor of the seed that owes refs_one_source_seed_owed (20261221081135) each text stored
-- before the one source rule whose edges that rule can change. The seed is no statement of this
-- migration: one statement over every comment, ask, issue message and latest document version
-- would hold the deploy's migrate step for a time that grows with the data and that the runner's
-- five-minute statement timeout does not bound safely (INFRA-4847's ruling on #10408). The forms
-- duty seeds instead, under its own lease, in batches of one short transaction each, by primary
-- key, one kind after another (refs.SeedOneSourceBatch, docs.Service.seedOneSource).
--
-- One row per kind, in the order the seed reads them (position). after_id is the last primary key
-- of that kind a committed batch read, null before the kind's first batch; done_at is when the
-- batch that read the kind to its end committed, null while any of it is left. A batch reads its
-- kind's row `for update`, so a batch and the move of the cursor it read commit together.
--
-- It creates one table and writes its four rows, reads no source table and takes no existing
-- table's lock; the release before neither reads nor writes it.
-- kept for one release: one-source-ref-repair
create table refs_one_source_seed_cursor (
  kind text primary key check (kind in ('ask', 'comment', 'message', 'artifact')),
  -- position is the fixed order the four kinds seed in, 1 to 4, read only by `order by position`
  -- (refs.oneSourceSeedCursorQuery) and never scanned; smallint is deliberate for a value of 1 to 4.
  -- squawk-ignore prefer-bigint-over-smallint
  position smallint not null unique,
  after_id uuid,
  done_at timestamptz
);
insert into refs_one_source_seed_cursor (kind, position) values
  ('ask', 1), ('comment', 2), ('message', 3), ('artifact', 4);
