-- 20261202061244_pull_request_closes.up.sql
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:b9b8793a7e46d93810448d55b6b0a4288bf405d20b3a9061ad2d2fe98db91638
--
-- One row per pull request, issue, rule and entry. The stale pull request close
-- pass (internal/dispatch/prclose) keeps the attempt state. The status is what
-- Dispatch checked before its newest close request, or the issue's status when
-- it recorded the attempt if it sent no close request. The close event uses
-- the status saved with the request that closed the pull request. The row's id
-- identifies the comment marker (<!-- dispatch-close: <id> -->).
--
-- A done or backlog entry is identified by the event that entered the status,
-- or by null if no event records it. An idle entry is identified by GitHub's
-- updated_at, stored as both idle_since and entered_at. Closed and dropped
-- entries are not retried. Refused writes and temporarily unwritable pull
-- requests are retried after new work, oldest refusal first.
-- close_sent_at marks a close request that may have applied. Dispatch clears
-- it on a non-rate-limit 4xx, or if GitHub reports the pull request open and
-- its issue events show no close by the App since the attempt's comment.
-- For a closed pull request with a comment, GitHub's issue events decide
-- whether the App closed it. If someone reopened a close by the App,
-- Dispatch records the close without another PATCH.
-- After a pass finds that an installation lacks the write grant, it reads
-- only stored closed heads and sent attempts. An unapplied sent close costs
-- one fresh read and one issue-events lookup before Dispatch clears the marker.
-- Until a later release removed it, the boot's repository rename pass rewrote repo
-- so attempts followed the pull request under its new name.
--
-- Creating the table and its indexes locks only the new relations and takes
-- SHARE ROW EXCLUSIVE on issues for the foreign key, until the transaction
-- commits. It reads, rewrites and backfills no stored rows.
-- The previous release neither reads nor writes the new table.
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:7ee6a5175f31572fe6c95a03061a3a573fe7aae6690b6dbf7d341baaf5f6006d
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:a1344d0d859780ebfb9d06fc5f629a97dcca342270154c7c2e8f4b54ed7d80ca
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:2fa48f6f99d3383492ac0c7980ea127c7ed095930ab40bf0948dc703c0bb66e8
--
-- The attempt also records the comment ID (`comment_id`) and when it was refused, dropped or
-- recorded closed (`refused_at`, `dropped_at`, `closed_at`).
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
