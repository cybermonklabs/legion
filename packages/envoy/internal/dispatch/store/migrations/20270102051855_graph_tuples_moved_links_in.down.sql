-- Run by hand, outside a transaction, as store/README.md says of a file that drops an index
-- `concurrently`: DROP INDEX CONCURRENTLY refuses to run inside one, and no runner applies a
-- rollback script. Nothing depends on this index, so it can be dropped on its own.
drop index concurrently if exists graph_tuples_moved_links_in;
