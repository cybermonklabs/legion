-- 20261206174741 creates upkeep functions and triggers on embeddings, graph_nodes and the five
-- owner tables, plus fill/check functions and a procedure. The triggers run only on later writes.
-- No migration calls the fill, its procedure or its completion check. The migration reads no
-- existing row, refuses none and rewrites none; both derived tables and the fill cursor were
-- created empty by 20261206174740.
select 0;
