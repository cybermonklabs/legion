-- owner: issues
--
-- A scratch migration of INFRA-7373's tester, on a branch that never merges: it runs the owner
-- check's scratch Postgres in CI. It writes no row of a table of another owner, which the check must refuse.
update events set actor = actor where false;
