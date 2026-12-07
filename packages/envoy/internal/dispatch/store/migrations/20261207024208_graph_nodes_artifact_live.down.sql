-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own. The object pass's orphan sweep then reads each live document node's row from graph_nodes
-- again, as it did before the index, and its version stays recorded, so no boot builds it again.
drop index concurrently if exists graph_nodes_artifact_live;
