-- replaces: 20261203165019_question_revisions_artifact_versions_triggers.up.sql sha256:a0e265d71af52cce8e2b9fda42e9a28c5ef812d638cfbedd90e803f88d81354f
-- 20261203165019_question_revisions_artifact_versions_triggers.up.sql — the question map's two
-- revision triggers on `artifact_versions`, which run artifact_versions_question_revisions()
-- (20261203165018) and move a version's document and the stamp of each slot a write leaves or
-- takes.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `artifact_versions` alone (waits for writers only, never for
-- readers), under a 500ms `lock_timeout`. While its lock request waits for a writer already in
-- flight, every later writer of `artifact_versions` queues behind it. The bound keeps that queue to
-- half a second, and the runner then applies the migration again. A database that ran e46dcf5c's
-- text of 20261203165018 already holds these triggers, and `create or replace trigger` replaces
-- each with the same definition, so it boots.
--
-- Its census is select 0: it refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger artifact_versions_question_revisions_written after insert or delete on artifact_versions
  for each row execute function artifact_versions_question_revisions();
create or replace trigger artifact_versions_question_revisions_changed after update of artifact_id, number, markdown on artifact_versions
  for each row when (old.artifact_id is distinct from new.artifact_id or old.number is distinct from new.number or old.markdown is distinct from new.markdown)
  execute function artifact_versions_question_revisions();
