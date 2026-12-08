-- owner: issues
--
-- A scratch migration of INFRA-7373's tester for round 18, on a branch that never merges:
-- it runs the owner check's scratch Postgres in CI. It writes no row.
update issues set title = title where false;
