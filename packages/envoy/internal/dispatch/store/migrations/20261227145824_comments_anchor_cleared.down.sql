-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and a settlement's read of the resolved comments a clear left with no block id then reads
-- every comment anchored on the document through comments_anchor_artifact again.
drop index concurrently if exists comments_anchor_cleared;
