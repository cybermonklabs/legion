-- Run only after every process that uses this outcome table has stopped.
-- The rollback drops refused and unread observations. Successful branch observations remain.
drop trigger settle_repository_default_branch on repository_default_branches;
drop trigger store_repository_default_branch_outcome on repository_default_branch_outcomes;
drop function settle_repository_default_branch_outcome();
drop table repository_default_branch_outcomes;

delete from schema_migrations where version = 20261230033205;
