-- Run by hand, outside a transaction, as store/README.md says of a file that drops an index
-- `concurrently`: DROP INDEX CONCURRENTLY refuses to run inside one, and no runner applies a
-- rollback script. Nothing depends on this index, so it can be dropped on its own, and the list of a
-- person's nodes then visits graph_tuples once for each of these ties. The version row stays, so no
-- boot builds the index again.
drop index concurrently if exists graph_tuples_person_nodes_in;
