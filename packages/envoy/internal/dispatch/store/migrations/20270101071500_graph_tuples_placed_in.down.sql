-- Run by hand outside a transaction. The read that the index serves then takes longer.
drop index concurrently if exists graph_tuples_placed_in;
