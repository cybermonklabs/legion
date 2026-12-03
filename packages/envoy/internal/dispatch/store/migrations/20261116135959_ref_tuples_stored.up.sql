-- 20261116135959_ref_tuples_stored.up.sql
--
-- Whether the store holds the citation a refs row is the projection of, row by row:
--   ref_tuples_stored   one row, under the refs row's own key, for each refs row this release's
--                       writer of an item's refs rows inserted beside the `mentions` tuple it
--                       states out of the item's node for that row - a comment's, a message's or an
--                       ask's citation (refs.Replacement.Queue, the seed) - in the same
--                       transaction, and for each row of an older build's the backfill and an ask's
--                       answer writer state the tuple of (graphcensus's writeCitations,
--                       inboxwrite's queueMarkCitations). A refs row with no row here is any other:
--                       one the release before this one wrote, a document's row, whose citations
--                       another child moves, and a row whose item or far end the store cannot key,
--                       which states no tuple.
--
-- It is the row's marker for that one relation, and the edge view reads it (migration
-- 20261126045005): the refs arm answers a row that has no row here and the store's citation arm the
-- tuple of a row that has one. The marker is the row's and not its source's. A test on the
-- comment's, message's or ask's own marker would split the arm by source, and a build of the
-- release before this one, editing or re-indexing an item this release wrote during a roll or
-- after a rollback, inserts refs rows for that item that state no tuple: under a source marker
-- they would be answered by neither arm. Under this one each such row has no row here, so the refs
-- arm answers it, as 20261109215947 has block_refs rows decide for themselves. A row that build
-- deletes retracts nothing, and the store's arm answers no tuple whose row is gone: the key
-- cascades a deleted refs row's marker with it, so a row that build deletes and inserts again
-- stands unmarked.
--
-- A table of its own, and not a column of refs: adding a column takes ACCESS EXCLUSIVE on the
-- table, which holds off every reader of it too, and refs is one of the tables that long reads
-- hold, so no migration takes that lock on it.
--
-- The table is new and holds no row, and no existing refs row has a row here, which is true of
-- each, since no writer before this one stated a citation. The foreign key takes SHARE ROW
-- EXCLUSIVE on refs for its catalogue write and holds it until the migration commits, at once,
-- since no statement after it waits on anything: the lock waits only for the writers of refs, and
-- for no reader, and holds off each writer queued behind it for that write alone. No statement
-- takes ACCESS EXCLUSIVE on refs, and none takes a lock of another table but the new one, so the
-- migration closes no cycle with a write of refs of the release still serving. Half a second
-- bounds the wait, as 20261116124447 bounds its own: past it the migration fails with 55P03 having
-- applied nothing, the writes go on, and the runner applies it again
-- (pgmigrate.LockTimeoutAttempts). The release before this one never reads or writes the table, so
-- the two roll side by side; rolling back past this migration is an image rollback alone, and the
-- table left behind is read by nothing of that release.
set local lock_timeout = '500ms';

create table ref_tuples_stored (
  from_kind text not null,
  from_id text not null,
  to_kind text not null,
  to_id text not null,
  primary key (from_kind, from_id, to_kind, to_id),
  foreign key (from_kind, from_id, to_kind, to_id)
    references refs (from_kind, from_id, to_kind, to_id) on delete cascade
);
