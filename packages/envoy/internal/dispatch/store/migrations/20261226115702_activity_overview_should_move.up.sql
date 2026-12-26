-- The three inputs the Should move card needs, on the Overview's own derived rows
-- (dispatch-activity-overview): the issue's priority, whether a session holds it now, and when
-- it last changed. The pass reads them from `issues` as it reads the rest, which is how this
-- server's other modules read that table.
alter table activity_overview_issue
    -- This column copies issues.priority, whose check constraint bounds it to 0–3.
    -- squawk-ignore prefer-bigint-over-smallint
    add column priority smallint,
    add column claimed boolean not null default false,
    add column changed_at_source timestamptz;

-- The card reads the unclaimed, unblocked, open issues of priority 0 or 1 that have not changed
-- since the checkpoint, so this is the order it reads them in.
-- This release creates the projection table before any worker can write it.
-- squawk-ignore require-concurrent-index-creation
create index activity_overview_issue_should_move
    on activity_overview_issue (project_key, priority, changed_at_source)
    where state = 'open' and not blocked and not claimed;
