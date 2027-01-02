create table harness_runs (
    id uuid primary key,
    kind text not null check (kind in ('rewrite', 'define')),
    ref text not null,
    session uuid unique,
    winning_attempt uuid unique,
    bearer_sha256 bytea unique,
    actor_grant jsonb not null,
    state text not null default 'open' check (state in ('open', 'ended')),
    result jsonb,
    rewrite_basis jsonb,
    ends_at timestamptz not null,
    seen_seq bigint not null default 0,
    starts integer not null default 0,
    consumer text,
    starters text[] not null default '{}',
    consumer_expires_at timestamptz,
    created_at timestamptz not null default now(),
    check ((session is null) = (winning_attempt is null)),
    check ((session is null) = (bearer_sha256 is null))
);

create table harness_run_attempts (
    id uuid primary key,
    run_id uuid not null references harness_runs(id) on delete cascade,
    starter text not null,
    bearer_sha256 bytea unique not null,
    unique (run_id, starter)
);
