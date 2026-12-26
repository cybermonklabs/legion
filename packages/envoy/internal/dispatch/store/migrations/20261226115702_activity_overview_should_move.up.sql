-- The three inputs the Should move card needs, on the Overview's own derived rows
-- (dispatch-activity-overview): the issue's priority, whether a session holds it now, and when
-- it last changed. The pass reads them from `issues` as it reads the rest, which is how this
-- server's other modules read that table.
alter table activity_overview_issue
    add column priority smallint,
    add column claimed boolean not null default false,
    add column changed_at_source timestamptz;

-- The card reads the unclaimed, unblocked, open issues of priority 0 or 1 that have not changed
-- since the checkpoint, so this is the order it reads them in.
create index activity_overview_issue_should_move
    on activity_overview_issue (project_key, priority, changed_at_source)
    where state = 'open' and not blocked and not claimed;
