-- replaces: 20261220005643_ci_commit_statuses.up.sql sha256:0f4de7ec00a5d19c02668b4c6bf1fd72c2612fcc2f134fd3e1f5ace6f3bdb93d
create table ci_commit_statuses (
    repo text not null,
    repository_id bigint not null,
    head_sha text not null,
    context text not null,
    status_id bigint,
    state text,
    created_at timestamptz,
    target_url text not null default '',
    description text not null default '',
    body_omitted boolean not null default false,
    read_at timestamptz,
    -- read_status holds an HTTP status, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    read_status integer,
    read_phase text,
    first_stored_at timestamptz not null,
    last_delivery_at timestamptz,
    last_message_at timestamptz not null,
    stream_seq bigint not null,
    stream_epoch bigint not null,
    delivery text not null,
    constraint ci_commit_statuses_held_status check (
        (state is null) = (created_at is null) and (state is not null or body_omitted)
    )
);

create unique index ci_commit_statuses_context on ci_commit_statuses (lower(repo), head_sha, context);
