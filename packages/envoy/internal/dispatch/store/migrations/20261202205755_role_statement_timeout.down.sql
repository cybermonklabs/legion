-- 20261202205755_role_statement_timeout.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, in the database it ran
-- in: it takes that role's default statement_timeout there away, so each session of the role
-- that starts after it runs with no bound of the role's, as before the migration. The sessions
-- open before it keep 30 s until they end. The last statement deletes the migration's version
-- row, so the next boot of a release that carries it applies it again.
do $$
begin
	execute format('alter role %I in database %I reset statement_timeout', current_user, current_database());
end
$$;
delete from schema_migrations where version = 20261202205755;
