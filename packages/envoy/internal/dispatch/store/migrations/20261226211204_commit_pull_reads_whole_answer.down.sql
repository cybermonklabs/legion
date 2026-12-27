-- 20261226211204_commit_pull_reads_whole_answer.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261226211204 serving, after the down files of 20261226211209, 20261226211208,
-- 20261226211207, 20261226211206 and 20261226211205: it restores commit_pull_reads as it stood
-- before the up file, with neither the trigger, its function nor the marker column. It locks
-- commit_pull_reads alone, so it never holds one table's lock while it waits for another's, and a
-- writer of the release before that runs beside it closes no lock cycle with it. It deletes the
-- migration's version row last, so the next boot of a release that carries it applies it again.
drop trigger commit_pull_reads_whole_answer on commit_pull_reads;
drop function commit_pull_reads_whole_answer();
alter table commit_pull_reads drop column answered_whole_at;

delete from schema_migrations where version = 20261226211204;
