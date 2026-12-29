alter table workflow_run_reports
    drop column testing_notice_due_at,
    drop column failed_checks,
    drop column tested_head;
