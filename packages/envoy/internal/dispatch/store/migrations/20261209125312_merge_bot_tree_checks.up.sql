-- census: 20261209125312_merge_bot_tree_checks.census.sql
-- New state only: no existing table is read, locked or rewritten.
create table merge_bot_tree_checks (
    repo text not null,
    id uuid not null,
    kind text not null,
    head_sha text not null,
    head_ref text not null,
    base_sha text not null,
    members jsonb,
    verdict text,
    staging uuid,
    state text not null,
    check_run bigint,
    ci_run bigint,
    ci_sends int not null default 0,
    conclusion text,
    intended_at timestamptz not null default now(),
    sending_at timestamptz,
    done_at timestamptz,
    primary key (repo, id)
);

create unique index merge_bot_tree_checks_merge_group on merge_bot_tree_checks (repo, head_sha) where kind = 'merge_group';
create unique index merge_bot_tree_checks_head on merge_bot_tree_checks (repo, head_sha, staging) where kind = 'head';
create index merge_bot_tree_checks_unfinished on merge_bot_tree_checks (repo, state) where state <> 'done';
