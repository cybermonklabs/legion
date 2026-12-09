-- replaces: 20261203165020_question_revisions_artifacts_triggers.up.sql sha256:db87c42dabcb10f47df1b65bf6e01b81f6075d8ba3491dc32ca25336bf16dd82
-- 20261203165020_question_revisions_artifacts_triggers.up.sql — the question map's three revision
-- triggers on `artifacts`, which run artifacts_question_revisions() (20261203165018) and move a
-- document, and the owner issue where the row is, or was, its issue's primary spec.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `artifacts` alone (waits for writers only, never for readers),
-- under a 500ms `lock_timeout`. While its lock request waits for a writer already in flight, every
-- later writer of `artifacts` queues behind it. The bound keeps that queue to half a second, and
-- the runner then applies the migration again. A database that ran e46dcf5c's text of
-- 20261203165018 already holds these triggers, and `create or replace trigger` replaces each with
-- the same definition, so it boots.
--
-- Its census is select 0: it refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger artifacts_question_revisions_inserted after insert on artifacts
  for each row when (new.is_primary)
  execute function artifacts_question_revisions();
create or replace trigger artifacts_question_revisions_changed after update on artifacts
  for each row when (old.project_key is distinct from new.project_key or old.slug is distinct from new.slug or old.ref_key is distinct from new.ref_key
    or old.issue_key is distinct from new.issue_key or old.is_primary is distinct from new.is_primary)
  execute function artifacts_question_revisions();
create or replace trigger artifacts_question_revisions_deleted after delete on artifacts
  for each row execute function artifacts_question_revisions();
