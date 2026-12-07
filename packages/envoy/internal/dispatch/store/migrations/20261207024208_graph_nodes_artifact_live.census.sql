-- An ordinary, non-unique, partial btree over graph_nodes, built concurrently. It refuses no row
-- and rewrites no row. Its build takes SHARE UPDATE EXCLUSIVE, whatever the table's size, and no
-- ordinary read or write of graph_nodes waits on that lock. Every column that it indexes and tests
-- exists already, so this census counts nothing.
select 0;
