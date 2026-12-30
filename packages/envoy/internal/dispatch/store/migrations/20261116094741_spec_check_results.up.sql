-- replaces: 20261116094741_spec_check_results.up.sql sha256:5356fef3c095ed30edaa36d6c15bcf3b595861725c7a48eafc274ccaca75739c
-- replaces: 20261116094741_spec_check_results.up.sql sha256:bc79a2499618c4e68c5565f2c2ce845c4bbaf8a6fb40cc0311f8c4f4d7bb5018
-- replaces: 20261116094741_spec_check_results.up.sql sha256:1a1b3fce6c0d6ae0fdb733d15fe64fb1da7b612763c6752e466ab63a452538f8
-- replaces: 20261116094741_spec_check_results.up.sql sha256:6bb2fcff539d7fd6b5e074acb2f627a8474b1a56871db8841df4b60670f044d4
-- replaces: 20261116094741_spec_check_results.up.sql sha256:fa427f49df9006db033d29cfc666e0f0e8dede3d230d8655338bfdc834b13848
create table spec_check_results (
    id uuid primary key default gen_random_uuid(),
    seq bigint generated always as identity unique,
    project_key text not null,
    repository text not null,
    check_id text not null,
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    procedure_digest text not null,
    job text not null,
    leg text not null,
    check_run_id bigint not null check (check_run_id > 0),
    run_id bigint not null check (run_id > 0),
    attempt integer not null check (attempt > 0),
    verdict text not null check (verdict in ('pass', 'fail', 'could_not_run')),
    attestation jsonb not null,
    session text not null,
    recorded_at timestamptz not null default now()
);

-- The read: every result of one project at one commit, by check, in record order.
create index spec_check_results_commit on spec_check_results (project_key, commit_sha, check_id);
