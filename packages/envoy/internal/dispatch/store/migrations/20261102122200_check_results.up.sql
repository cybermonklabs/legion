-- replaces: 20261102122200_check_results.up.sql sha256:2d1e587785cc27fd7ca355cc5477f245479fc2a2354d0ec32e6674ec3e87b4f7
-- replaces: 20261102122200_check_results.up.sql sha256:b921c3fda08ec1a9b0b8e0a263704d01c5a9a2a82ac4a8f68a836ec0756afeae
-- replaces: 20261102122200_check_results.up.sql sha256:53e9ec869c5a665ce2c313715f1f70931cd955c024a9c9d9340d1c69b8b456b0
-- replaces: 20261102122200_check_results.up.sql sha256:e3da2d719281fb8ec66529f1b82c6add8276d53d49a193af4e927444a49c3820
create table check_results (
    id uuid primary key default gen_random_uuid(),
    issue_key text not null references issues (key) on delete cascade,
    check_issue_key text not null references issues (key) on delete cascade,
    check_artifact_id uuid not null references artifacts (id) on delete cascade,
    check_block_id text not null,
    check_version integer not null,
    check_sha256 text not null,
    role text not null check (role ~ '^[a-z-]{1,32}$'),
    surface text not null default '',
    run text not null default '',
    observed text not null default '',
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    negative_control text not null default '',
    failed integer not null default 0 check (failed >= 0),
    skipped integer not null default 0 check (skipped >= 0),
    excluded integer not null default 0 check (excluded >= 0),
    verdict text not null check (verdict in ('pass', 'fail')),
    screenshots text[] not null default '{}',
    session text not null default '',
    actor jsonb not null,
    created_at timestamptz not null default now(),
    event_seq bigint,
    check (verdict <> 'pass' or (failed = 0 and skipped = 0 and excluded = 0))
);

-- The Verification tab's read: every result of one check, newest first.
create index check_results_check on check_results (check_artifact_id, check_block_id, created_at desc);
-- Every result an issue recorded, for the issue's own reads.
create index check_results_issue on check_results (issue_key);
