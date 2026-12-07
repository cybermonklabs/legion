-- 20261207104631 restates the view graph_edge_links, which changes the catalog alone: a view stores
-- no row, and replacing a view reads no stored row of the tables it names. It does not read,
-- rewrite or refuse any existing row.
select 0;
