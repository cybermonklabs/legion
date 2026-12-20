-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the tuple arm of graph_edges, as an in-direction edge read sends it (refs'
-- readEdgeRows), then reads the node's inbound tuples through graph_tuples_as_of_in again and
-- sorts them.
drop index concurrently if exists graph_tuples_current_in;
