-- 20261225064828_repository_default_branches.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261225064828 serving: it drops the table the up file added, which no earlier build
-- reads or writes. It deletes the migration's version row last, so the next boot of a release that
-- carries it applies it again.
drop table repository_default_branches;

delete from schema_migrations where version = 20261225064828;
