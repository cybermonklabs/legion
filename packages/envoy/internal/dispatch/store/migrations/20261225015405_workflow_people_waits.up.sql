set local statement_timeout = '1s';
set local lock_timeout = '500ms';

-- Keep an architect's exact ask revision and declaration with its issue.
create table workflow_people_waits (
    issue_key text not null references issues(key) on delete cascade,
    id uuid not null,
    ask_id uuid not null,
    ask_revision integer not null check (ask_revision > 0),
    declaration_event bigint not null check (declaration_event > 0),
    acknowledged_event bigint check (acknowledged_event > 0),
    primary key (issue_key, id),
    unique (issue_key, ask_id, ask_revision),
    unique (issue_key, declaration_event)
);
