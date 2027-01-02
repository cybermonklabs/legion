-- Run by hand, outside a transaction, as store/README.md says of a file that drops an index
-- `concurrently`: DROP INDEX CONCURRENTLY refuses to run inside one, and no runner applies a
-- rollback script. No constraint depends on this index, so it can be dropped on its own. Without it
-- the longest lists of a person's nodes get no answer where they are paged from graph_tuples: for a
-- reader from whom something is hidden, and for every reader of a server older than person_nodes.
-- Where person_nodes stands, the save that first ties a session of thousands of deliveries to its
-- person runs past the limit of a statement.
drop index concurrently if exists graph_tuples_person_nodes_in;
