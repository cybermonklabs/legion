-- Run by hand, outside a transaction, as store/README.md says of a file that drops an index `concurrently`. No constraint
-- depends on this index. The store may have dropped graph_tuples_person_nodes_in already. Without both, a person's longest
-- lists get no answer for a reader from whom something is hidden. So build that one again first, with the statement of
-- 20261231110458_graph_tuples_person_nodes_in.up.sql.
drop index concurrently if exists graph_tuples_person_ties_in;
