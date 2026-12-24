create table pull_request_window_check_first_reads (
    repo text not null,
    number integer not null,
    head_sha text not null,
    records jsonb not null,
    updated_at timestamptz not null default now(),
    required_check_started_at timestamptz,
    primary key (repo, number, head_sha)
);
