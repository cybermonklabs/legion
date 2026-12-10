-- 20261210055750 creates artifact_deletions, a new table, with its check, its foreign key to
-- artifacts, and the function and two triggers on it that move a document's question-map revision
-- for each write of its mark. The table does not exist when the census is taken, no row of
-- artifacts is refused, read or rewritten, the triggers run only on later writes of the new
-- table, and the lock the foreign key takes on artifacts is released with the migration's own
-- transaction, so the count is 0.
select 0;
