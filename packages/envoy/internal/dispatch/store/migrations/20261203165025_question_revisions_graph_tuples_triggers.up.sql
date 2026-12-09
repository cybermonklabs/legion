-- replaces: 20261203165025_question_revisions_graph_tuples_triggers.up.sql sha256:734e2c7609cd2c101eb8bacc3a2990ff00216bfeabf445d93c11c4110844d040
-- 20261203165025_question_revisions_graph_tuples_triggers.up.sql — the question map's three
-- revision triggers on `graph_tuples`, which run graph_tuples_question_revisions()
-- (20261203165018) and move each document whose document_blocks row holds a copy tuple's from
-- node, for a `copied_from` tuple to an ask on either side of a write.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `graph_tuples` alone (waits for writers only, never for readers),
-- under a 500ms `lock_timeout`. While its lock request waits for a writer already in flight, every
-- later writer of `graph_tuples` queues behind it. The bound keeps that queue to half a second, and
-- the runner then applies the migration again. A database that ran e46dcf5c's text of
-- 20261203165018 already holds these triggers, and `create or replace trigger` replaces each with
-- the same definition, so it boots.
--
-- Its census is select 0: it refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger graph_tuples_question_revisions_inserted after insert on graph_tuples
  for each row when (new.kind = 'copied_from' and new.to_kind = 'ask')
  execute function graph_tuples_question_revisions();
create or replace trigger graph_tuples_question_revisions_changed after update on graph_tuples
  for each row when ((old.kind = 'copied_from' and old.to_kind = 'ask') or (new.kind = 'copied_from' and new.to_kind = 'ask'))
  execute function graph_tuples_question_revisions();
create or replace trigger graph_tuples_question_revisions_deleted after delete on graph_tuples
  for each row when (old.kind = 'copied_from' and old.to_kind = 'ask')
  execute function graph_tuples_question_revisions();
