-- Drops four tables that no server reads. What they hold is progress and marks, which no other table needs:
-- the moves and the reads of pull requests that a removed pass owed, the mark of a start that searched without
-- BM25, and the position of a pass over the questions about words that was never built.
--
-- No .down.sql: no release at or above the rollback floor reads or writes these tables.

-- legion-envoy-v38.0.0 stopped using pull_request_attribution_moves.
-- squawk-ignore ban-drop-table
drop table public.pull_request_attribution_moves;

-- legion-envoy-v38.0.0 stopped using pull_request_reads_owed.
-- squawk-ignore ban-drop-table
drop table public.pull_request_reads_owed;

-- legion-envoy-v59.8.0 stopped using search_builtin_ranking.
-- squawk-ignore ban-drop-table
drop table public.search_builtin_ranking;

-- legion-envoy-v69.0.0 has shipped, and no release up to it ever used word_records_cursor.
-- squawk-ignore ban-drop-table
drop table public.word_records_cursor;
