-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own. The object pass then reads issues from the start of its key, testing each issue for its
-- node, as it did before the index, and its version stays recorded, so no boot builds it again.
drop index concurrently if exists issues_node_unmarked;
