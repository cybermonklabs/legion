-- replaces: 20261203165027_question_revisions_projects_triggers.up.sql sha256:a3f8044a091803d251f8d153a17f83d110d489ccf053b774d46370a7a118c4d2
-- 20261203165027_question_revisions_projects_triggers.up.sql — the question map's one revision
-- trigger on `projects`, which runs projects_question_revisions() (20261203165018) and moves the
-- project whose access its record holds.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `projects` alone (waits for writers only, never for readers), under
-- a 500ms `lock_timeout`. While its lock request waits for a writer already in flight, every later
-- writer of `projects` queues behind it. The bound keeps that queue to half a second, and the
-- runner then applies the migration again. A database that ran e46dcf5c's text of 20261203165018
-- already holds this trigger, and `create or replace trigger` replaces it with the same definition,
-- so it boots.
--
-- Its census is select 0: it refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger projects_question_revisions_changed after update on projects
  for each row when (old.owner is distinct from new.owner or old.visibility is distinct from new.visibility)
  execute function projects_question_revisions();
