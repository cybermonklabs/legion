-- Each failed merge-group run attempt keeps its cause independently of head outcomes.
-- A new table: no existing rows are read, locked or rewritten; older builds do not use it.
create table merge_bot_run_causes (
    repo text not null,
    run bigint not null,
    attempt integer not null,
    group_sha text not null,
    at timestamptz not null,
    verdict text not null check (verdict in ('lands', 'leaves', 'splits', 'runs_again', 'unknown')),
    named integer[] not null,
    tests text[] not null,
    cancelled boolean not null,
    primary key (repo, run, attempt),
    check (verdict in ('leaves', 'splits') or cardinality(named) = 0)
);

create index merge_bot_run_causes_at on merge_bot_run_causes (repo, at);
