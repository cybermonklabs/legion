-- 20261230125920_one_process_maintenance.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, in the database it ran
-- in: it takes the database's default max_parallel_maintenance_workers away, so each session that
-- starts after it takes the server's value again, as before the migration. The sessions open before
-- it keep 0 until they end. The last statement deletes the migration's version row, so the next boot
-- of a release that carries it applies it again.
do $$
begin
	execute format('alter database %I reset max_parallel_maintenance_workers', current_database());
end
$$;
delete from schema_migrations where version = 20261230125920;
