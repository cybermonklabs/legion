-- owner: issues
--
-- A scratch migration of INFRA-7373's tester for round 19, on a branch that never merges:
-- it runs the owner check's scratch Postgres in CI. It writes no row of events, a table that
-- platform owns, and the check must refuse it.
update events set id = id where false;
