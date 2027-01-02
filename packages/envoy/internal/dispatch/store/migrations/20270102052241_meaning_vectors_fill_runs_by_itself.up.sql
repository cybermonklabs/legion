-- 20270102052241_meaning_vectors_fill_runs_by_itself.up.sql: every fill of meaning_vectors that is not done runs to its end by itself.
--
-- A search reads meaning_vectors only once the fill is done, so a fill that waits for somebody keeps its database on the
-- search over embeddings. Earlier migrations paused the fill of a database that held vectors until somebody recorded a
-- backup, and paused it again with a stop before the comments. Here each fill that is not done needs no backup, has no
-- stop, and is no longer paused, one that somebody paused by hand too. A fill that is done keeps its row, its pause too.
-- meaning_vectors_fill_batch stays as it is: with pause_before empty it goes on from kind to kind by itself.
--
-- Rollback: 20270102052241_meaning_vectors_fill_runs_by_itself.down.sql.
set local lock_timeout = '500ms';
updatX public.meaning_vectors_fill set requires_backup = false, pause_before = null, paused = false where not done;
