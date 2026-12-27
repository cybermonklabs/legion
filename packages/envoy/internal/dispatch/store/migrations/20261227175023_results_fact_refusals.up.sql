-- Store a GitHub refusal with its cause where the results fact was unread.
-- The replacement checks admit every state allowed by the old checks. A refusal
-- uses the earlier schema's reason and failure columns so both builds can read it.
alter table commit_pull_coverage
    -- squawk-ignore ban-drop-constraint
    drop constraint commit_pull_coverage_unread_reason_check,
    add constraint commit_pull_coverage_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_refused' or failure is not null)
    ) not valid;

alter table branch_commit_reads
    -- squawk-ignore ban-drop-constraint
    drop constraint branch_commit_reads_unread_reason_check,
    -- squawk-ignore ban-drop-constraint
    drop constraint branch_commit_reads_check2,
    add constraint branch_commit_reads_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_bound') = (failure is not null)
    ) not valid;

alter table commit_holds_unread
    -- squawk-ignore ban-drop-constraint
    drop constraint commit_holds_unread_unread_reason_check,
    -- squawk-ignore ban-drop-constraint
    drop constraint commit_holds_unread_check,
    add constraint commit_holds_unread_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_bound') = (failure is not null)
    ) not valid;

alter table pull_request_merge_unread
    -- squawk-ignore ban-drop-constraint
    drop constraint pull_request_merge_unread_unread_reason_check,
    -- squawk-ignore ban-drop-constraint
    drop constraint pull_request_merge_unread_check,
    add constraint pull_request_merge_unread_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_bound') = (failure is not null)
    ) not valid;
