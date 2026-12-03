-- Each of the six side tables (comment_block_nodes, message_block_nodes, ask_block_nodes,
-- comment_block_ref_nodes, message_block_ref_nodes, ask_block_ref_nodes) is a new empty table with
-- a foreign key to its parent table on delete cascade, a composite foreign key to graph_nodes
-- (kind, id) added NOT VALID, and an index over (node_kind, node_address). No existing row of any
-- parent table or graph_nodes is read, refused, or rewritten. The number of existing rows this
-- migration would refuse or rewrite is therefore 0.
select 0;
