-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and a settlement's read of the closed asks a clear left with no block id then reads every
-- ask anchored on the document through asks_anchor_artifact_id again.
drop index concurrently if exists asks_anchor_cleared;
