-- message_nodes is a new empty side table with a primary key referencing messages (id) on delete
-- cascade (deferrable initially deferred), a composite foreign key to graph_nodes (kind, id) added
-- NOT VALID, and an index message_nodes_address over (node_kind, node_address). No existing row of
-- messages or graph_nodes is read, refused, or rewritten. The number of existing rows this
-- migration would refuse or rewrite is therefore 0.
select 0;
