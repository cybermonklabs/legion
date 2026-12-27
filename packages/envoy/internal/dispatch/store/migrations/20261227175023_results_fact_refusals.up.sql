-- Store a GitHub refusal with its cause where the results fact was unread, and what the refusal
-- proves (refusal): repository_unreadable for a 403 or a repository with no installation,
-- pull_request_or_branch_not_found for a pull request's 404 or a branch GitHub does not have,
-- commit_not_found for a compare's 404. The replacement checks admit every state allowed by the
-- old checks. A refusal uses the earlier schema's reason and failure columns so both builds can
-- read it; the earlier build writes no refusal column, so a row it writes over a refusal may keep
-- one, which no reader reads beside another reason.
alter table commit_pull_coverage
    add column refusal text,
    -- squawk-ignore ban-drop-constraint
    drop constraint commit_pull_coverage_unread_reason_check,
    add constraint commit_pull_coverage_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_refused' or failure is not null and refusal is not null)
        and refusal in ('repository_unreadable', 'pull_request_or_branch_not_found', 'commit_not_found')
    ) not valid;

alter table branch_commit_reads
    add column refusal text,
    -- squawk-ignore ban-drop-constraint
    drop constraint branch_commit_reads_unread_reason_check,
    -- squawk-ignore ban-drop-constraint
    drop constraint branch_commit_reads_check2,
    add constraint branch_commit_reads_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_bound') = (failure is not null)
        and (unread_reason <> 'read_refused' or refusal is not null)
        and refusal in ('repository_unreadable', 'pull_request_or_branch_not_found', 'commit_not_found')
    ) not valid;

alter table commit_holds_unread
    add column refusal text,
    -- squawk-ignore ban-drop-constraint
    drop constraint commit_holds_unread_unread_reason_check,
    -- squawk-ignore ban-drop-constraint
    drop constraint commit_holds_unread_check,
    add constraint commit_holds_unread_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_bound') = (failure is not null)
        and (unread_reason <> 'read_refused' or refusal is not null)
        and refusal in ('repository_unreadable', 'pull_request_or_branch_not_found', 'commit_not_found')
    ) not valid;

alter table pull_request_merge_unread
    add column refusal text,
    -- squawk-ignore ban-drop-constraint
    drop constraint pull_request_merge_unread_unread_reason_check,
    -- squawk-ignore ban-drop-constraint
    drop constraint pull_request_merge_unread_check,
    add constraint pull_request_merge_unread_unread_reason_check check (
        unread_reason in ('read_failed', 'read_bound', 'read_refused')
        and (unread_reason <> 'read_bound') = (failure is not null)
        and (unread_reason <> 'read_refused' or refusal is not null)
        and refusal in ('repository_unreadable', 'pull_request_or_branch_not_found', 'commit_not_found')
    ) not valid;
