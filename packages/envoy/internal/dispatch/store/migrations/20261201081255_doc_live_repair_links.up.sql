-- 20261201081255_doc_live_repair_links.up.sql
--
-- INFRA-4848: the links a document's last settlement wrote into its live room when it repaired the
-- room's email links, kept for the next settlement (docs.clearSettlementPending,
-- docs.settlement.planRepairs).
--
--   artifact_id  the document, one row at most.
--   links        a jsonb array of {block_id, text, target}: each link that repair wrote, by the
--                block id of its textblock, its text and its href. Never empty: a settlement whose
--                repair wrote no link deletes the row instead.
--
-- The settlement's live repair can add a link to text the room holds with no link, for a pasted
-- address the renderer cannot write as the email rule reads it. A person's keystroke made before
-- that write reached their editor, and applied after it, can leave the link on part of an address:
-- Yjs puts a character typed at the link's end inside it or after it by the two writers' client
-- ids. The next settlement, which that keystroke starts, takes off each link of this row the room
-- still holds under the same block id and target whose text is no longer its target's whole
-- address or whose address goes on past it, and repairs the textblock again. The row is written in
-- the statement that deletes the document's pending settlement, only where that statement deletes
-- a row, as doc_closed_edit_sources is; each write of the document through the write path drops
-- the entries of the blocks it changed, and a rebuild drops the row. So the memory survives a
-- restart between the two settlements, as the settlement's other state does.
--
-- A new table: no existing row is read, refused or rewritten. The foreign key takes SHARE ROW
-- EXCLUSIVE on artifacts for the migration's short transaction, which holds artifacts writes
-- behind it for that long and no read, within pgmigrate.LockTimeout's five seconds; its on delete
-- cascade keeps that release's document deletes working, a deleted document taking its row with
-- it.
--
-- The release before this one neither reads nor writes the table, so the two roll side by side
-- (cmd/dispatch/README.md, "Database migrations"). A settlement by that release leaves a row as it
-- is, and a write by it drops no entry, so a row it leaves names a link its next settlement here
-- may find written over; the next settlement by this release deletes the row or writes it again.
-- Rolling back past this migration is an image rollback alone; the table left behind is read by
-- nothing.
create table doc_live_repair_links (
  artifact_id uuid primary key references artifacts(id) on delete cascade,
  links jsonb not null
);
