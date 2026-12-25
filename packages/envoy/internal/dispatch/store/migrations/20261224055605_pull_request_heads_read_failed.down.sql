-- 20261224055605_pull_request_heads_read_failed.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261224055605 serving, since that release's reconcile reads the column, and before
-- the down files of 20261224055604, 20261224055603, 20261224055602 and 20261224055601: it restores
-- pull_request_heads as it stood before the up file, without read_failed_at. It locks
-- pull_request_heads alone. It deletes the migration's version row last, so the next boot of a
-- release that carries it applies it again.
alter table pull_request_heads drop column read_failed_at;

delete from schema_migrations where version = 20261224055605;
