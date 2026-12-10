-- 20261210055750 creates artifact_deletions, a new table, with its check and its foreign key to
-- artifacts. The table does not exist when the census is taken, no row of artifacts is refused,
-- read or rewritten, and the lock the foreign key takes on artifacts is released with the
-- migration's own transaction, so the count is 0.
select 0;
