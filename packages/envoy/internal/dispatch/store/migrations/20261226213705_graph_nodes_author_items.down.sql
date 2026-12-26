-- Run by hand outside a transaction. Without the index the same look scans public.graph_nodes.
drop index concurrently if exists public.graph_nodes_author_items;
