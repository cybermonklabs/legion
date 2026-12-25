-- 20261225232431_pull_request_merge_unread.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261225232431 serving: it drops the table the up file added, with its index, which
-- no earlier build reads or writes. It deletes the migration's version row last, so the next boot
-- of a release that carries it applies it again.
drop table pull_request_merge_unread;

delete from schema_migrations where version = 20261225232431;
