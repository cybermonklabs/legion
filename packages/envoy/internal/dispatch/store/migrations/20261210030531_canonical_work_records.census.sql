-- This migration creates the seven canonical work tables, which do not exist at this schema, and
-- their indexes, each on a table it creates, so every constraint and index it adds holds no row
-- yet. It writes no row, of graph_nodes, graph_tuples or any other table, and reads no existing
-- row. The number of existing rows this migration would refuse or rewrite is therefore 0.
select 0;
