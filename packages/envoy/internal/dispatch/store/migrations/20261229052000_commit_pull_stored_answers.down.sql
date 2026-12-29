drop table commit_pull_account_rereads;
drop table commit_pull_answer_rereads;
drop table commit_pull_read_minutes;
update commit_pull_reads set not_before = now() + interval '72 hours' where not_before = '9999-12-31 00:00:00+00';
-- squawk-ignore ban-drop-column
alter table commit_pull_reads drop column reread_at;
-- squawk-ignore ban-drop-column
alter table commit_pull_reads drop column answered_at;
