-- 20261202233927_doc_room_state.up.sql
--
-- One row per document holding its history generation, stored head version and removal state.
-- Each transaction that changes a document's stored history writes this row; a document with
-- no row yet gets one at its next change.
--
-- No foreign key (as doc_compaction_owed): a removal deletes the artifact's row in its own
-- transaction (removeArtifact), and the room state row outlives it with removed set, so that a
-- process that missed the removal reads it. The next removal deletes removed rows older than a day.
-- No backfill: a backfill reads all of doc_updates, and a reader that finds no row reads the
-- history, as the release before this one, which neither reads nor writes the table, does.
--
-- A new table: nothing existing is read, locked or rewritten here, and the release before this
-- one neither reads nor writes it, so it serves beside this release while a deploy rolls.
create table doc_room_state (
  artifact_id uuid primary key,
  generation bigint not null default 0,
  head bigint not null default 0,
  removed boolean not null default false,
  removed_at timestamptz,
  check (removed = (removed_at is not null))
);

create index doc_room_state_removed_at on doc_room_state (removed_at) where removed;

-- The read role reads by column. A deployed database can run this migration after the role's own,
-- 20261224052013, which grants only the tables that stand. A fresh one runs this first, where the
-- role may not exist yet, and that migration then makes the grant.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, generation, head, removed, removed_at) on public.doc_room_state to dispatch_reader;
  end if;
end
$$;
