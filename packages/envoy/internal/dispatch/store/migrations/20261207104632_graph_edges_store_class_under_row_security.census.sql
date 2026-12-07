-- 20261207104632 restates the view graph_edges and replaces dispatch_node_visible, which change the
-- catalog alone: a view stores no row, and replacing a view or a function reads no stored row of
-- the tables it names. It does not read, rewrite or refuse any existing row.
select 0;
