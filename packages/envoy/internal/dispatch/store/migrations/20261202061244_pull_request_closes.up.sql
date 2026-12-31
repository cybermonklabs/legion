-- replaces: 20261202061244_pull_request_closes.up.sql sha256:b9b8793a7e46d93810448d55b6b0a4288bf405d20b3a9061ad2d2fe98db91638
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:7ee6a5175f31572fe6c95a03061a3a573fe7aae6690b6dbf7d341baaf5f6006d
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:a1344d0d859780ebfb9d06fc5f629a97dcca342270154c7c2e8f4b54ed7d80ca
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:2fa48f6f99d3383492ac0c7980ea127c7ed095930ab40bf0948dc703c0bb66e8
-- replaces: 20261202061244_pull_request_closes.up.sql sha256:7a5df5a78545f4a48bd1c5f3d57dc1ad8042fb2bf3165e8d9341d5f5d0dfd3e5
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
