-- Keep the authority that a takeover transfers separate from the issue's parent link.
create table issue_managers (
    issue_key text primary key references issues(key) on delete cascade,
    tree text not null,
    authority_parent text not null,
    revision bigint not null check (revision > 0),
    operation uuid not null
);
