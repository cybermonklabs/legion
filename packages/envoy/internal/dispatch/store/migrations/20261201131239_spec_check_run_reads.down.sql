-- 20261201131239_spec_check_run_reads.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261201131239 serving: the release before it reads none of what this drops. It loses the record
-- of every run Dispatch read, so a release that carries the migration reads each such run again
-- while GitHub still holds its report, and writes its results a second time. The results already
-- written stay in spec_check_results. The last statement deletes the migration's version row, so
-- the next boot of a release that carries it applies it again.
drop table spec_check_run_reads;
delete from schema_migrations where version = 20261201131239;
