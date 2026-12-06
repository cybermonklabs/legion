-- 20261206174740 creates the partitioned meaning_project_graph, meaning_exact_rows and the fill's
-- empty cursor table. It creates a project's empty partition and HNSW indexes for every existing
-- project, and a trigger to do the same for new projects. It reads no row of embeddings or
-- graph_nodes, refuses no row and rewrites none: every table it writes is one it creates, empty.
select 0;
