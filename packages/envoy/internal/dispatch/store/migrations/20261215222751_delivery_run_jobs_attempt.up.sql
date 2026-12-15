-- 20261215222751_delivery_run_jobs_attempt.up.sql
--
-- The attempt each stored job ran in. A run's row and its job rows are each a register over a
-- version, and a write replaces a row only with an answer at or above the version it holds: for a
-- job, the attempt GitHub names on the job (its run_attempt), then a finished job over an
-- unfinished one (delivery.upsertRunJobs). The intake's read, the repair of an owed read, the
-- reconcile's listing and the job events' read can each land an older jobs answer after a newer
-- one, and a job of a re-run carries the name of the job it re-runs, so without the attempt a late
-- answer of attempt 1 replaces attempt 2's job by its name.
--
--   delivery_run_jobs.run_attempt the job's attempt as GitHub's answer named it. Every row written
--                                 before this migration takes the attempt its run's row names, the
--                                 attempt whose jobs the run's rows stood for; a row of a run naming
--                                 none stays null.
--
-- The ALTER adds a nullable column with no default, a catalog write. The UPDATE then rewrites each
-- job row whose run names an attempt, once, with delivery_run_jobs_changed disabled around it: no
-- page and no reader of the change log reads the column, so filling it logs no change. The
-- statements run in the migration's one transaction, and the ALTER holds ACCESS EXCLUSIVE on
-- delivery_run_jobs until it commits, so every read and write of the table waits for the backfill,
-- one pass over its rows, and no write lands while the trigger is off.
--
-- The release before this one neither reads nor writes the column: while both run, its job writes
-- leave the column as they find it on the rows they update, and null on the rows they insert. This
-- release reads a stored row naming no attempt as a job of the attempt its run's row names
-- (delivery.upsertRunJobs), so such a row is never ranked below a late answer of an earlier
-- attempt.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- alter table delivery_run_jobs drop column run_attempt;
-- delete from schema_migrations where version = 20261215222751;
alter table delivery_run_jobs add column run_attempt integer;

alter table delivery_run_jobs disable trigger delivery_run_jobs_changed;

update delivery_run_jobs j
set run_attempt = r.run_attempt
from delivery_runs r
where r.repo = j.repo and r.run_id = j.run_id and r.run_attempt is not null;

alter table delivery_run_jobs enable trigger delivery_run_jobs_changed;
