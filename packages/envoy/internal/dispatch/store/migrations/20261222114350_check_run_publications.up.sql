-- A release that only publishes merge-window keeps using its own tables during a rolling deploy.
create table check_run_verdicts (
    repo text not null,
    head_sha text not null,
    check_name text not null,
    check_run_id bigint not null,
    conclusion text not null check (conclusion in ('success', 'failure')),
    title text not null,
    summary_sha256 text not null,
    decision_revision bigint not null default 0,
    app_id bigint not null default 0,
    posted_at timestamptz not null,
    confirmed boolean not null default true,
    primary key (repo, head_sha, check_name)
);

create table check_run_post_attempts (
    id bigint generated always as identity primary key,
    installation text not null,
    attempted_at timestamptz not null,
    repo text not null default '',
    head_sha text not null default '',
    check_name text not null default '',
    unresolved boolean not null default false,
    creates_run boolean not null default false,
    received_run_id bigint not null default 0,
    observe_after timestamptz,
    success_held_until timestamptz
);
create index check_run_post_attempts_installation_time on check_run_post_attempts (installation, attempted_at);
create index check_run_post_attempts_unresolved on check_run_post_attempts (repo, head_sha, check_name) where unresolved;
