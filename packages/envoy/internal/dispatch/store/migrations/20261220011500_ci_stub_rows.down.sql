-- Run by hand, after the image is rolled back past this migration and the stub rows are deleted
-- (the CI repair guide's rollback, docs/site/src/content/docs/dispatch/server/ci-repair.md): restores
-- the three tables as the release before this one wrote them and drops the repair's view and
-- functions. The not null columns come back first: a stub row left behind holds null in one, so its
-- statement fails before anything is dropped.
alter table ci_check_runs
    alter column repository_id set not null,
    alter column name set not null,
    alter column app_id set not null,
    alter column app_slug set not null,
    alter column check_suite_id set not null,
    alter column status set not null,
    alter column html_url set not null;
alter table ci_check_suites
    alter column repository_id set not null,
    alter column app_id set not null,
    alter column app_slug set not null,
    alter column status set not null,
    alter column lists_pull_request set not null,
    alter column updated_at set not null;
alter table ci_workflow_runs
    alter column check_suite_id set not null,
    alter column path set not null,
    alter column event set not null,
    alter column status set not null,
    alter column updated_at set not null;
drop view ci_repair_needs;
drop function ci_suite_short(bigint, integer);
drop function ci_suite_current(bigint, timestamptz, smallint);
drop function ci_suite_newest_attempt(bigint);
alter table ci_check_runs drop constraint ci_check_runs_whole, drop column stub;
alter table ci_check_suites drop constraint ci_check_suites_whole, drop column stub;
alter table ci_workflow_runs drop constraint ci_workflow_runs_whole, drop column stub, drop column gone;
alter table ci_commit_status_by_creator drop column unknown_since;
