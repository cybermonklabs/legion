-- 0133_comments_written_version_backfill.up.sql
-- replaces: 0133_comments_written_version_backfill.up.sql sha256:f99b1b3a5808d82e11b6c05086c99fe013c3017b9aaa5b27c1dd17046ac099bd
--
-- Fills comments.written_version (0130) on the comments stored before 0130's trigger, with the
-- trigger's predicate: artifact_id set, anchor null. Nothing recorded the version current when such
-- a comment was written, so it takes the highest version of its document created at or before the
-- comment: the only record for those rows. A version's created_at is its transaction's start, so a
-- comment written while that transaction was still open can name that version. A comment the
-- trigger already recorded keeps its value, and one on a document with no version that old keeps
-- null and is not rewritten. Setting only this column fires no trigger: comments' update triggers
-- read an update of the body.
--
-- It takes comments EXCLUSIVE before it writes a row, as 0089 takes issues: the update alone locks
-- the rows it changes in the order they lie on disk, and a write that locks two of them in another
-- order would deadlock with it. The table lock is taken while this holds nothing, so a write it
-- waits for completes first and no write waits for it while it holds a row that write needs.
-- EXCLUSIVE blocks no read; it holds every comment write until this commits, which updates only the
-- unanchored comments of documents. Its own migration, so the transaction holds comments' lock
-- alone; 0134 fills asks.
--
-- The backfill fills a column that no release before `0130` reads; every release since this
-- migration reads it as the version of the document a comment without an anchor was written on
-- (`refs/graph.go`). It changes no value any reader had before `0130`.
-- replaces: 0133_comments_written_version_backfill.up.sql sha256:eb3665289947b9d515a30e9b6b8d64c2204506b840b7e39f4f8c1886fb08c73b
-- replaces: 0133_comments_written_version_backfill.up.sql sha256:904da64e6fb55cb173227109c0c1e455677a910413a74749fbb0c1e2790aa5dc
lock table comments in exclusive mode;

update comments c
set written_version = (
  select max(v.number) from artifact_versions v
  where v.artifact_id = c.artifact_id and v.created_at <= c.created_at
)
where c.artifact_id is not null
  and c.anchor is null
  and c.written_version is null
  and exists (
    select 1 from artifact_versions v
    where v.artifact_id = c.artifact_id and v.created_at <= c.created_at
  );
