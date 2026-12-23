-- 20261201131239_spec_check_run_reads.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261201131239 serving: the release before it reads none of what this drops. A row of
-- spec_check_run_reads is the record that Dispatch read an attempt of a run, and the results that
-- read wrote stay in spec_check_results, which this keeps. Without the record, a release that
-- carries the migration reads each such run again while GitHub still holds its report, and writes
-- its results a second time. So while the table holds a row this refuses, naming why, and changes
-- nothing: rolling back past 20261201131239 is an image rollback alone (`internal/dispatch/store/README.md`).
-- On an empty table it drops the table and deletes the migration's version row, so a release that
-- carries it applies it again at its next boot with DISPATCH_MIGRATE_STEP off, or its next
-- `envoy-dispatch migrate` with it on.
-- It is one statement, so the check, the drop and the delete are one transaction however it is
-- run, and a refusal leaves both the table and the version row; the lock keeps a row from landing
-- between the check and the drop.
do $$
declare
	reads bigint;
begin
	lock table spec_check_run_reads in access exclusive mode;
	select count(*) into reads from spec_check_run_reads;
	if reads > 0 then
		raise exception using
			errcode = 'object_not_in_prerequisite_state',
			message = format(
				'20261201131239_spec_check_run_reads.down.sql refuses: spec_check_run_reads holds %s '
				'record(s) of CI-results runs Dispatch read, and the results those reads wrote stay in '
				'spec_check_results, so dropping the table would let a release that carries 20261201131239 '
				'read those runs again and write their results a second time. Nothing was changed; '
				'roll back past 20261201131239 with the image alone.',
				reads);
	end if;
	drop table spec_check_run_reads;
	delete from schema_migrations where version = 20261201131239;
end $$;
