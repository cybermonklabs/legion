-- pgmigrate:non-transactional
-- replaces: 20261204124954_events_issue_status_marks.up.sql sha256:f37f93534a3c53ff348499593461d8fc2064c6702a4e8cf255c74d257f96da04
-- replaces: 20261204124954_events_issue_status_marks.up.sql sha256:39435206d57510fc0b05d2c532659de55fa0916f3273c0121b9a7a8ace3a6a5c
-- Serves metrics.Population.readStatusMarks for status-bearing issue events by issue_key, created_at and id.
create index concurrently if not exists events_issue_status_marks
    on events (issue_key, created_at, id)
    where type like 'issue.%' and payload->>'status' is not null;
