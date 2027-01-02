-- 20270102043500_embeddings_vector_whole_checked.up.sql
--
-- The check was added unproven, so that the drop of the column held its lock for a moment only. This scan lets reads
-- and writes pass.
alter table public.embeddings validate constraint embeddings_vector_whole;

-- The searches by meaning wait for this row, and a database without one vector could drop the column before its fill
-- had ended. This is not in the migration that drops the column, which locks embeddings against every read and so
-- locks no other table.
update public.meaning_vectors_fill set done = true where not done;
