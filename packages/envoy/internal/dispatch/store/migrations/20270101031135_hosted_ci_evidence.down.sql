drop table hosted_ci_census_requests;
drop table hosted_ci_censuses;
-- squawk-ignore require-concurrent-index-deletion
drop index ci_event_parked_copy_holes;
delete from ci_event_parked where reason = 'body_omitted';
alter table ci_event_parked
  -- squawk-ignore ban-drop-constraint
  drop constraint ci_event_parked_reason_check,
  add constraint ci_event_parked_reason_check
    check (reason in ('undecodable', 'no_handler', 'poison', 'lock_conflict')) not valid;
alter table ci_event_positions
  drop column coverage_commit_at,
  drop column coverage_since;
alter table ci_workflow_jobs
  drop column conflict;
alter table ci_workflow_runs
  drop column conflict,
  drop column attempt_started_at;
