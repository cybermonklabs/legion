-- 20270102043500_embeddings_vector_whole_checked.up.sql
--
-- The check was added unproven, so that the drop of the column held its lock for a moment only. This scan lets reads
-- and writes pass.
alter table public.embeddings validate constraint embeddings_vector_whole;
