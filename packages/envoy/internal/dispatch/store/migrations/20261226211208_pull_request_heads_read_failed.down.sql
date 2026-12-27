-- 20261226211208_pull_request_heads_read_failed.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261226211208 serving, since that release's reconcile reads the column, and before
-- the down files of 20261226211207, 20261226211206, 20261226211205 and 20261226211204: it restores
-- pull_request_heads as it stood before the up file, without read_failed_at. It locks
-- pull_request_heads alone. It deletes the migration's version row last, so the next boot of a
-- release that carries it applies it again.
alter table pull_request_heads drop column read_failed_at;

delete from schema_migrations where version = 20261226211208;
