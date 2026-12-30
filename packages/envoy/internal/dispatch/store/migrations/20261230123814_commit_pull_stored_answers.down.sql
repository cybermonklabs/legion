drop table commit_pull_read_minutes;
-- squawk-ignore ban-drop-column
alter table commit_pull_reads drop column answered_at;
