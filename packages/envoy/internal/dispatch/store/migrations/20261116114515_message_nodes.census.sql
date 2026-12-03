-- 20261116114515 creates two new empty tables (message_nodes, with a primary key referencing
-- messages (id) on delete cascade deferrable initially deferred, a composite foreign key to
-- graph_nodes (kind, id), and an index message_nodes_address over (node_kind, node_address); and
-- messages_tuples_owed, with a primary key referencing messages (id) on delete cascade), one
-- trigger function and one after-insert trigger on messages, and nothing else: no existing row of
-- messages or graph_nodes is read, refused, or rewritten, and the trigger runs only on inserts
-- written after it. The SHARE ROW EXCLUSIVE locks taken on messages and graph_nodes are released
-- with the migration's own transaction, and the migration takes no ACCESS EXCLUSIVE lock on
-- either. The number of existing rows this migration would refuse or rewrite is therefore 0.
select 0;
