-- Run by hand, outside a transaction, as store/README.md says of a file that drops an index
-- `concurrently`: DROP INDEX CONCURRENTLY refuses to run inside one, and no runner applies a
-- rollback script. No constraint depends on this index, so it can be dropped on its own. Without it
-- the longest lists of a person's nodes get no answer from a server that pages them from
-- graph_tuples, and where person_nodes stands, the save that first ties a session of thousands of
-- deliveries to its person runs past the limit of a statement.
drop index concurrently if exists graph_tuples_person_nodes_in;
