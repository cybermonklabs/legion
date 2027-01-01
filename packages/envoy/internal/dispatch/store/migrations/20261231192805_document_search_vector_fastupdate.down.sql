-- 20261231192805_document_search_vector_fastupdate.down.sql
--
-- The rollback an operator runs by hand. The index document_search_vector queues new entries again, and the write
-- that fills the queue empties it. It deletes this migration's version row, so the next start of a build that holds
-- the migration turns the queue off again.
alter index public.document_search_vector reset (fastupdate);
delete from public.schema_migrations where version = 20261231192805;
