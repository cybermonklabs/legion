-- On a lasting image rollback, stop the new writers before applying this file.
-- The earlier schema keeps the failure but represents a refusal as a failed read.
begin;

update commit_pull_coverage set unread_reason = 'read_failed' where unread_reason = 'read_refused';
alter table commit_pull_coverage
    drop constraint commit_pull_coverage_unread_reason_check,
    add constraint commit_pull_coverage_unread_reason_check check (unread_reason in ('read_failed', 'read_bound'));

update branch_commit_reads set unread_reason = 'read_failed' where unread_reason = 'read_refused';
alter table branch_commit_reads
    drop constraint branch_commit_reads_unread_reason_check,
    add constraint branch_commit_reads_unread_reason_check check (unread_reason in ('read_failed', 'read_bound')),
    add constraint branch_commit_reads_check2 check ((unread_reason = 'read_failed') = (failure is not null));

update commit_holds_unread set unread_reason = 'read_failed' where unread_reason = 'read_refused';
alter table commit_holds_unread
    drop constraint commit_holds_unread_unread_reason_check,
    add constraint commit_holds_unread_unread_reason_check check (unread_reason in ('read_failed', 'read_bound')),
    add constraint commit_holds_unread_check check ((unread_reason = 'read_failed') = (failure is not null));

update pull_request_merge_unread set unread_reason = 'read_failed' where unread_reason = 'read_refused';
alter table pull_request_merge_unread
    drop constraint pull_request_merge_unread_unread_reason_check,
    add constraint pull_request_merge_unread_unread_reason_check check (unread_reason in ('read_failed', 'read_bound')),
    add constraint pull_request_merge_unread_check check ((unread_reason = 'read_failed') = (failure is not null));

delete from schema_migrations where version = 20261227175023;

commit;
