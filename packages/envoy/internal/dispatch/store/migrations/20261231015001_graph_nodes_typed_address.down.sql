-- Run by hand outside a transaction. An image rollback can leave this index in place, since it changes
-- no answer. Its migration version stays recorded, so the background index build makes it again.
drop index concurrently if exists graph_nodes_typed_address;
