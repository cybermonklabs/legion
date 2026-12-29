-- Run by hand, outside a transaction, as store/README.md says of a file that drops an index
-- `concurrently`: DROP INDEX CONCURRENTLY refuses to run inside one, and no runner applies a
-- rollback script. Nothing depends on this index, so it can be dropped on its own, and graph_edges'
-- reads into a requirement or a check, and its arm of those two kinds, then read other indexes of
-- graph_tuples and sort. The version row stays, so no boot builds the index again.
drop index concurrently if exists graph_tuples_requirement_check_in;
