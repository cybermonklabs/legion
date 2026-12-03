-- 20261202061244_pull_request_closes.up.sql
--
-- One row per pull request, issue, rule and entry. The stale pull request close
-- pass (internal/dispatch/prclose) keeps the attempt state and the issue's status
-- when it records the attempt. The row's id identifies the comment
-- marker (<!-- dispatch-close: <id> -->), so a retry can find the same comment.
--
-- A done or backlog entry is identified by the event that entered the status,
-- or by null if no event records it. An idle entry is identified by GitHub's
-- updated_at, stored as both idle_since and entered_at. Closed and dropped
-- entries are not retried. Refused writes and temporarily unwritable pull
-- requests are retried after new work, oldest refusal first.
-- close_sent_at marks a close request about to be sent and is cleared if
-- GitHub refuses that request with a 4xx status other than a rate limit.
-- The boot's repository rename pass rewrites repo so attempts follow the pull
-- request under its new name.
--
-- Creating the table and its indexes locks only the new relations and takes
-- SHARE ROW EXCLUSIVE on issues for the foreign key, until the transaction
-- commits. It reads, rewrites and backfills no stored rows. The census answers
-- zero, and the previous release neither reads nor writes the new table.
create table pull_request_closes (
    id bigint generated always as identity primary key,
    repo text not null,
    number integer not null,
    issue_key text not null references issues(key),
    rule text not null check (rule in ('done', 'backlog', 'idle')),
    status text not null,
    entry_event bigint,
    idle_since timestamptz,
    entered_at timestamptz not null,
    comment_id bigint,
    commented_at timestamptz,
    close_sent_at timestamptz,
    closed_at timestamptz,
    refused_at timestamptz,
    dropped_at timestamptz,
    attempted_at timestamptz not null default now(),
    check (
        (rule in ('done', 'backlog') and idle_since is null)
        or (rule = 'idle' and entry_event is null and idle_since is not null)
    ),
    check ((commented_at is null) = (comment_id is null)),
    check (closed_at is null or dropped_at is null),
    unique nulls not distinct (repo, number, issue_key, rule, entry_event, idle_since)
);

create index pull_request_closes_unfinished on pull_request_closes (repo, number)
    where closed_at is null and dropped_at is null;
