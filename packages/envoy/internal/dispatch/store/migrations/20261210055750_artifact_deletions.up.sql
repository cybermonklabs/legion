-- 20261210055750_artifact_deletions.up.sql
--
-- A document of an issue or a project is deleted and restored, and its rows stay: its versions,
-- its comments, its asks, its reviews and its links are kept, and the document is marked deleted
-- with who deleted it and when (DELETE /api/v1/artifacts/{id}, POST
-- /api/v1/artifacts/{id}/restores, and their /api/v2 rows). The schema has no room for the mark
-- today: the removal of an untouched document that came before this deleted the row.
--
-- The mark is a table of its own, keyed by the document, and no column of artifacts: an added
-- column takes ACCESS EXCLUSIVE on artifacts for its catalog write, behind every long read of a
-- document and in front of every read after it, and artifacts is on the list of tables that long
-- reads hold, on which store's TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation
-- refuses that lock. search_text_versions_spec (20261202072449) keeps its marks out of
-- search_text_versions for the same reason.
--
-- artifact_deletions holds one row for each document a delete has marked at least once:
--
--   artifact_id   the document's artifacts row, whose delete takes this row with it.
--   deleted_at    when the delete marked the document, its transaction's now(); null once a
--                 restore has cleared the mark.
--   deleted_by    the actor that deleted the document, in the jsonb every other actor column of
--                 this schema holds (artifacts.created_by, comments.deleted_by); null once a
--                 restore has cleared the mark.
--   delete_count  how many times the document has been deleted.
--
-- A document is deleted while its row holds deleted_at. A document with no row has never been
-- deleted: it reads live, with a count of 0, which is how every document stored before this
-- migration reads. The delete inserts the row, or sets the mark again on the row a restore
-- cleared, and adds one to delete_count, in one statement (DELETE /api/v1/artifacts/{id} and its
-- /api/v2 row). The restore sets deleted_at and deleted_by back to null and keeps the row, so
-- delete_count survives it. A room instance records the count when its room loads, and the append
-- gate refuses every run of a room instance that recorded a lower count than the row holds, as it
-- refuses one to a document whose mark is set: the room was open when the delete committed, so it
-- holds whatever its browsers typed after it, which the store must not take, and the mark alone
-- cannot say so once a restore has cleared it. Such a room stores nothing after the delete,
-- whether or not the restore has committed and whether or not the room has been closed.
--
-- artifact_deletions_deleted_together holds the two columns of the mark to one another: a
-- document is deleted with both set, and restored with neither. The table is created empty, so
-- the check is valid from its creation and no row is read to prove it.
--
-- The question map reads the mark beside the document's row (refs.QuestionMap) and answers no
-- question for a document its delete marked, so each write of the mark moves the document's
-- question-map revision, as each write of every other table a map reads moves its keys
-- (20261203165018_question_map_revisions). artifact_deletions_question_revisions() bumps the
-- document the row's old and new values name (question_document_bump), and two plain row
-- triggers run it after the write, as artifact_versions' run theirs:
--
--   - artifact_deletions_question_revisions_written, after each insert and each delete, with no
--     WHEN clause: the delete's insert sets the mark. A cascade from artifacts also runs this
--     trigger. Both it and the artifacts trigger call a bump that records each document once
--     per transaction, so whichever runs second returns from the bump's probe.
--   - artifact_deletions_question_revisions_changed, after an update that names artifact_id,
--     deleted_at or deleted_by and changes one of them (its column list and WHEN clause): the
--     delete's upsert that sets the mark again on a row a restore cleared, and the restore's
--     clear.
--
-- An update of delete_count alone, or one that writes the mark as it stands, moves nothing; the
-- delete adds to the count only in the statement that sets the mark. So every writer of the mark,
-- raw SQL included, moves the revision, and the delete and the restore bump nothing themselves.
--
-- Locks. create table writes the catalog, and its foreign key takes SHARE ROW EXCLUSIVE on
-- artifacts, which waits for the writers of artifacts that are in flight and for no read, until
-- the migration's transaction commits, bounded by the runner's lock_timeout; a writer of artifacts
-- that comes meanwhile waits for that commit. No row of artifacts is read or rewritten. create
-- function writes the catalog alone, and create trigger takes SHARE ROW EXCLUSIVE on
-- artifact_deletions, which this transaction created and no other can see, so it waits for
-- nothing. That is why the triggers are here and not in a migration of their own, as the nine
-- tables' of 20261203165018 are: a transaction that holds the lock of one table a map reads while
-- it waits for another's can close a cycle with a writer of both, and this one waits for artifacts
-- alone, holding no other table's lock that anyone can wait for. Made in one transaction with the
-- table, the triggers are there for every write the table ever takes.
--
-- The roll. The release before this one names no artifact_deletions table: it neither reads nor
-- writes it, so it serves beside this one while the release rolls, and it reads a document this
-- release deletes as live, as it would read a column it did not name. With a document this
-- release deleted, the release before:
--
--   - shows the document and writes it: an upload under its name, an edit, a document socket and
--     a settlement each land in the rows the delete kept, and the restore brings each back with
--     the document.
--   - serves a page that sends no count of the document's deletes with its document socket, and
--     this release admits such a socket by no count of the page's (docs' admitDeleteFence). A
--     room of this release that such a page typed into while the document was deleted refuses
--     those keystrokes by the count the room loaded at, and closes, and the page's reconnect
--     reaches a room loaded after the restore, which takes what the page kept as it takes any
--     reconnect's.
--   - removes the artifacts row of a document nobody wrote in, a deleted one among them, which
--     takes that document's row here with it, and marks none; the restore of that document then
--     answers 404 ARTIFACT_NOT_FOUND.
--   - opens, at an issue's reopen and in its ask repair, only the asks resolved withdrawn, so it
--     leaves the document_deleted asks of a deleted document closed.
--   - shows the withdrawn source as resolved in a settlement it runs of a copy of a deleted
--     document's block ask, and the copy's next settlement on this release opens the copy's own
--     ask (docs' copiedAskSources).
--
-- An image rollback leaves the table and its triggers behind, and the release before does not
-- read it. The trigger function calls question_document_bump, so the rollback of the question
-- map's revisions by hand (20261203165018_question_map_revisions.down.sql) comes after this table
-- is dropped, which drops its triggers with it.
create table artifact_deletions (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    deleted_at timestamptz,
    deleted_by jsonb,
    delete_count bigint not null default 0,
    constraint artifact_deletions_deleted_together check ((deleted_at is null) = (deleted_by is null))
);

create function artifact_deletions_question_revisions() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    perform question_document_bump(old.artifact_id);
  end if;
  if tg_op <> 'DELETE' then
    perform question_document_bump(new.artifact_id);
  end if;
  return null;
end $$;

create trigger artifact_deletions_question_revisions_written after insert or delete on artifact_deletions
  for each row execute function artifact_deletions_question_revisions();
create trigger artifact_deletions_question_revisions_changed after update of artifact_id, deleted_at, deleted_by on artifact_deletions
  for each row when (old.artifact_id is distinct from new.artifact_id or old.deleted_at is distinct from new.deleted_at
    or old.deleted_by is distinct from new.deleted_by)
  execute function artifact_deletions_question_revisions();
