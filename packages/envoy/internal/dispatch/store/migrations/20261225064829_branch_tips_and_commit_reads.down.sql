-- 20261225064829_branch_tips_and_commit_reads.down.sql
--
-- The rollback an operator runs by hand on a lasting image rollback, with no process of the release
-- that carries 20261225064829 serving: it drops the two tables the up file added, which no earlier
-- build reads or writes; branch_commits, which the up file left as it was, stays. It deletes the
-- migration's version row last, so the next boot of a release that carries it applies it again.
drop table branch_commit_reads;
drop table branch_tips;

delete from schema_migrations where version = 20261225064829;
