-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own. The object pass then reads artifacts from the start of its key, testing each document for
-- its node, as it did before the index, and its version stays recorded, so no boot builds it
-- again.
drop index concurrently if exists artifacts_node_unmarked;
