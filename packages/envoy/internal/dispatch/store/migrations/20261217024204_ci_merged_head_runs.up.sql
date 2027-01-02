-- replaces: 20261217024204_ci_merged_head_runs.up.sql sha256:09bf631bed45eece331c2a4f65216dc896b4ba797cc07c20713e9d79bde02772
-- replaces: 20261217024204_ci_merged_head_runs.up.sql sha256:b7125e798af3e8a9e6b1b653e5e17cf8d92d6de8ea9371129c0c8ac640251245
create table ci_merged_head_runs (
    repo text not null,
    head_sha text not null,
    check_key text not null,
    name text not null,
    check_run_id bigint not null,
    status text not null,
    conclusion text not null,
    url text not null,
    app_id text not null,
    observed_at text not null,
    -- pull_request stays integer: it holds a pull_request_heads number, which is integer.
    -- squawk-ignore prefer-bigint-over-int
    pull_request integer not null,
    source text not null,
    written_at timestamptz not null default now()
);

create unique index ci_merged_head_runs_key on ci_merged_head_runs (lower(repo), head_sha, check_key);
