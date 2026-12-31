alter table workflow_run_reports
  drop column notice,
  drop column checks_not_passed,
  drop column tested_commit;
