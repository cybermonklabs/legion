-- 20261203071001_artifact_versions_version_count_triggers.up.sql — the two triggers on
-- artifact_versions that keep 20261203071000's artifact_version_counts equal to each artifact's
-- count of versions.
--
--   - artifact_versions_version_count_insert (AFTER INSERT FOR EACH STATEMENT, referencing
--     new_rows) adds each artifact's inserted rows to its row of artifact_version_counts.
--   - artifact_versions_version_count_delete (AFTER DELETE FOR EACH STATEMENT, referencing
--     old_rows) takes each artifact's deleted rows away from its row of artifact_version_counts.
-- Both call artifact_versions_version_count, which 20261203071000 creates and whose header says
-- how a writer stores a row that is not there yet and adds to one that is.
--
-- Before this migration commits, no trigger fires on a version write, so no write stores a row,
-- and every reader counts each artifact's versions with count(*) (api's keptVersionCount). From
-- its commit on, a version write of an artifact with no row stores the artifact's whole count,
-- the versions written before the triggers among them, and a version write of an artifact with a
-- row adds its delta. `create trigger` waits for every transaction that has written
-- artifact_versions, so every version write either committed before the triggers, while no row
-- was stored, or runs its statement after them and fires them.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create trigger`, so the
-- pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit` (catalog-only: no row
-- of any existing table is read or rewritten). `create trigger` takes SHARE ROW EXCLUSIVE on
-- artifact_versions (waits for writers only, never for readers), under a 500ms `lock_timeout`
-- shorter than `deadlock_timeout`, and this migration locks no other existing table, for the
-- reason 20261203071000 gives.
set local lock_timeout = '500ms';

create trigger artifact_versions_version_count_insert
  after insert on public.artifact_versions
  referencing new table as new_rows
  for each statement
  execute function public.artifact_versions_version_count();

create trigger artifact_versions_version_count_delete
  after delete on public.artifact_versions
  referencing old table as old_rows
  for each statement
  execute function public.artifact_versions_version_count();
