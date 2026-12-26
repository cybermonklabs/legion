-- The Overview's derived rows (dispatch-activity-overview). One row of each issue's derived
-- state, and one row saying what the last pass read and through when. A loop woken by the issue
-- changes fills both; no request writes either.
create table activity_overview_issue (
    issue_key text primary key references issues(key) on delete cascade,
    project_key text not null,
    -- open, done, closed_other, or unknown for an issue whose rows name no state. An issue of no
    -- known state is never counted as one of a known state.
    state text not null check (state in ('open', 'done', 'closed_other', 'unknown')),
    blocked boolean not null default false,
    filed_at timestamptz not null,
    changed_at timestamptz not null
);
create index activity_overview_issue_scope on activity_overview_issue (project_key, filed_at);

-- One row, so a read takes one pass's state. observed_at is the moment that pass read;
-- complete_from is the first moment its rows are complete from while a first fill still loads
-- earlier ones, null when nothing is loading; failed_reason is why the rows are the ones of an
-- earlier pass, null when the last pass finished. These are the claim's own columns: a read
-- computes no claim of its own from scratch.
create table activity_overview_pass (
    one boolean primary key default true check (one),
    observed_at timestamptz not null,
    complete_from timestamptz,
    failed_reason text
);
