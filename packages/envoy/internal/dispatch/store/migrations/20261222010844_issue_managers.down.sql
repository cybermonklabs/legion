-- Run only after stopping builds that read issue_managers. This discards the
-- authority transferred by takeovers; it does not revert their parent moves.
-- Run with psql -v ON_ERROR_STOP=1 --single-transaction -f <file>.
set local lock_timeout = '5s';
drop trigger move_issue_authority_parent on issues;
drop function move_issue_authority_parent();
drop table issue_managers;
delete from schema_migrations where version = 20261222010844;
