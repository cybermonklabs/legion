-- replaces: 20261203165021_question_revisions_asks_triggers.up.sql sha256:b982aadc2ea65b85782680e956daadca662af9dd5cd839ba869e64a7dc6c0c98
-- replaces: 20261203165021_question_revisions_asks_triggers.up.sql sha256:7e0fedeee733664bbe9c912e0b7fedca1307a5da4b3632dda5368465348d96df
-- replaces: 20261203165021_question_revisions_asks_triggers.up.sql sha256:4aedf279d915aab5f839f8c4a91fd821a613fa58d8d8871a3c1b6386052e66d9
-- 20261203165021_question_revisions_asks_triggers.up.sql — the question map's two revision
-- triggers on `asks`, which run asks_question_revisions() (20261203165018) and move the documents
-- an ask names (its block's, its anchor's, its owner's) on each side of a write, and its owner on
-- a delete. An update that changes the document or the issue the ask names also moves the owner of
-- each side that names no document; a move between two documents moves those documents alone.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks: every statement is a `set` or `create or replace trigger`; no existing row is read or
-- rewritten. `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `asks` alone (waits for writers only, never for readers), under a
-- 500ms `lock_timeout`. While its lock request waits for a writer already in flight, every later
-- writer of `asks` queues behind it. The bound keeps that queue to half a second, and the runner
-- then applies the migration again. A database that ran e46dcf5c's text of 20261203165018 already
-- holds these triggers, and `create or replace trigger` replaces each with the same definition, so
-- it boots.
--
-- It refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger asks_question_revisions_written after insert or delete on asks
  for each row execute function asks_question_revisions();
create or replace trigger asks_question_revisions_changed after update of block_artifact_id, block_id, issue_key, artifact_id, anchor, state, question on asks
  for each row when (old.block_artifact_id is distinct from new.block_artifact_id or old.block_id is distinct from new.block_id
    or old.issue_key is distinct from new.issue_key or old.artifact_id is distinct from new.artifact_id
    or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
    or old.state is distinct from new.state or old.question is distinct from new.question)
  execute function asks_question_revisions();
