-- 20261202061244_pull_request_closes.up.sql
--
-- One row per pull request, rule and entry. Only the stale pull request close
-- pass (internal/dispatch/prclose) reads and writes the attempt state. It records
-- the attempt before writing to GitHub. The row's id identifies the comment
-- marker (<!-- dispatch-close: <id> -->), so a retry can find the same comment.
--
-- A done or backlog entry is identified by the event that entered the status,
-- or by null if no event records it. Once closed_at is set for that entry, the
-- pass skips it: reopening the pull request does not close it again until the
-- issue enters done or backlog again. An idle entry is identified by GitHub's
-- updated_at, stored as both idle_since and entered_at.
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
    entry_event bigint,
    idle_since timestamptz,
    entered_at timestamptz not null,
    comment_id bigint,
    commented_at timestamptz,
    closed_at timestamptz,
    attempted_at timestamptz not null default now(),
    check (
        (rule in ('done', 'backlog') and idle_since is null)
        or (rule = 'idle' and entry_event is null and idle_since is not null)
    ),
    check ((commented_at is null) = (comment_id is null)),
    unique nulls not distinct (repo, number, rule, entry_event, idle_since)
);
