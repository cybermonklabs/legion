-- 20270101084002_search_queues_emptied.down.sql
--
-- The rollback an operator runs by hand. An index keeps its entries, so this only deletes the migration's version row.
delete from public.schema_migrations where version = 20270101084002;
