drop index if exists activity_overview_issue_should_move;
alter table activity_overview_issue
    drop column if exists changed_at_source,
    drop column if exists claimed,
    drop column if exists priority;
