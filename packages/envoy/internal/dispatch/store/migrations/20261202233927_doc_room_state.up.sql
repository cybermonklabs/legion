-- 20261202233927_doc_room_state.up.sql
--
-- One row per document holding its history generation, stored head version and removal state.
-- Each transaction that changes a document's stored history writes this row; a document with
-- no row yet gets one at its next change.
--
-- No foreign key (as doc_compaction_owed): a removal deletes the artifact's row in its own
-- transaction (removeArtifact), and the room state row outlives it with removed set, so that a
-- process that missed the removal reads it. The next removal deletes removed rows older than a day.
-- No backfill: reading doc_updates would cross the pre-deploy census limit, and a reader with
-- no row reads the history.
--
-- The release before this one neither reads nor writes the table; its census answers 0.
create table doc_room_state (
  artifact_id uuid primary key,
  generation bigint not null default 0,
  head bigint not null default 0,
  removed boolean not null default false,
  removed_at timestamptz,
  check (removed = (removed_at is not null))
);

create index doc_room_state_removed_at on doc_room_state (removed_at) where removed;
