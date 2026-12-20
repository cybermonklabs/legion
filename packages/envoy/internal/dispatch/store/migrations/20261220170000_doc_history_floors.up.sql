-- 20261220170000_doc_history_floors.up.sql — each rebuilt document's history floor.
--
-- A rebuild replaces a document's whole stored history with one seed update (docs' RebuildTx).
-- Deleting or rewriting the replaced doc_updates rows inside the rebuild's transaction costs a heap
-- tuple and an index entry for each row, and the item cap allows about a million rows, which cold
-- takes many seconds. The rebuild instead writes the seed at a version above every stored one and
-- records that version here as the document's floor: every reader of the document's history reads
-- only its rows at or above the floor, and a deleter deletes the rows below it after the commit in
-- bounded batches (docs' deleteSupersededHistory). A document never rebuilt has no row and reads
-- its whole history.
--
-- No foreign key to artifacts: adding one would lock artifacts, which serving writes take. The
-- document's delete and an artifact's removal delete its row, as they delete its doc_updates rows.
--
-- A new table, created empty; no existing row is read or rewritten. The release before this one
-- neither reads nor writes it and reads every doc_updates row of a document, so no rebuild sets a
-- floor while a process of an earlier build is registered (docs' holdRoomForRebuild); rolling back
-- to that release first runs the deletion to completion with the application stopped
-- (envoy-dispatch history-floor-drain), after which no row below a floor remains for it to read.
create table doc_history_floors (
    artifact_id uuid primary key,
    floor bigint not null
);
