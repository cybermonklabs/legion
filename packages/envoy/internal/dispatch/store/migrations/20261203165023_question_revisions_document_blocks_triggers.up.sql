-- replaces: 20261203165023_question_revisions_document_blocks_triggers.up.sql sha256:3456f812e115661cf704f61350a448a2e625301d17f9390b820fbe78dfd8d206
-- 20261203165023_question_revisions_document_blocks_triggers.up.sql — the question map's three
-- revision triggers on `document_blocks`, which run document_blocks_question_revisions()
-- (20261203165018) and move the document of a block row that holds a stored address, on either
-- side of a write.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `document_blocks` alone (waits for writers only, never for
-- readers), under a 500ms `lock_timeout`. While its lock request waits for a writer already in
-- flight, every later writer of `document_blocks` queues behind it. The bound keeps that queue to
-- half a second, and the runner then applies the migration again. A database that ran e46dcf5c's
-- text of 20261203165018 already holds these triggers, and `create or replace trigger` replaces
-- each with the same definition, so it boots.
--
-- Its census is select 0: it refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger document_blocks_question_revisions_inserted after insert on document_blocks
  for each row when (new.node_address is not null)
  execute function document_blocks_question_revisions();
create or replace trigger document_blocks_question_revisions_changed after update on document_blocks
  for each row when ((old.artifact_id is distinct from new.artifact_id or old.block_id is distinct from new.block_id
      or old.node_kind is distinct from new.node_kind or old.node_address is distinct from new.node_address)
    and (old.node_address is not null or new.node_address is not null))
  execute function document_blocks_question_revisions();
create or replace trigger document_blocks_question_revisions_deleted after delete on document_blocks
  for each row when (old.node_address is not null)
  execute function document_blocks_question_revisions();
