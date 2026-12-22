-- A lost response must not apply a plan's management move twice, even after
-- another operation changes one of its children or the HTTP request key expires.
create table issue_sub_workflow_operations (
    operation uuid primary key,
    parent text not null references issues(key),
    terms jsonb not null,
    receipt jsonb not null
);
