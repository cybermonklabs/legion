-- 20270102131553_graph_supertags_folder.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, once no folder is left. The last statement
-- deletes the migration's version row, so the next boot of a release that carries it applies it again.
delete from public.graph_tuples where from_kind = 'supertag' and from_id = 'folder';
delete from public.graph_nodes where kind = 'supertag' and id = 'folder';
delete from schema_migrations where version = 20270102131553;
