-- 20261225064830_commit_pull_coverage.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261225064830 serving: it drops the table the up file added, with its index, which
-- no earlier build reads or writes. It deletes the migration's version row last, so the next boot
-- of a release that carries it applies it again.
drop table commit_pull_coverage;

delete from schema_migrations where version = 20261225064830;
