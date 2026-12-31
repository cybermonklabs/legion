-- A Job name belongs to the attempt that committed before the manager could create the Job.
create table codegraph_lists (
    test boolean primary key,
    revision bigint not null default 0 check (revision >= 0)
);
insert into codegraph_lists (test) values (false), (true);

create table codegraph_sources (
    test boolean not null references codegraph_lists (test),
    repository_id bigint not null check (repository_id > 0),
    repo text not null,
    default_branch text not null,
    enabled boolean not null default true,
    authorization_only boolean not null default false,
    fault jsonb,
    primary key (test, repository_id),
    check (test or not authorization_only),
    check ((test and not authorization_only) or fault is null)
);
create unique index codegraph_sources_enabled_repo on codegraph_sources (test, repo) where enabled;

create table codegraph_engines (
    test boolean not null references codegraph_lists (test),
    hash text not null,
    release text not null,
    archive_sha256 text not null,
    engine_json text not null,
    settings jsonb not null,
    state text not null check (state in ('preparing', 'active', 'retired', 'broken')),
    version bigint not null default 1,
    activated_at timestamptz,
    retire_at timestamptz,
    primary key (test, hash)
);

create table codegraph_chains (
    chain_id uuid not null default gen_random_uuid(),
    test boolean not null,
    repository_id bigint not null,
    engine_hash text not null,
    due_version bigint not null default 1,
    covered_version bigint not null default 0,
    last_run_sequence bigint not null default 0,
    last_success_at timestamptz,
    last_error text not null default '',
    state text not null default 'ready' check (state in ('ready', 'failing')),
    next_gc_at timestamptz not null,
    retired_at timestamptz,
    gc_stopped boolean not null default false,
    primary key (test, chain_id),
    unique (test, repository_id, engine_hash),
    foreign key (test, repository_id) references codegraph_sources (test, repository_id),
    foreign key (test, engine_hash) references codegraph_engines (test, hash),
    check (due_version >= covered_version)
);

create table codegraph_runs (
    run_id uuid primary key default gen_random_uuid(),
    test boolean not null references codegraph_lists (test),
    chain_id uuid,
    work_key text not null,
    run_sequence bigint,
    kind text not null check (kind in ('update', 'full', 'list', 'withdraw', 'bucket-gc', 'retire', 'fetch-probe')),
    request jsonb not null,
    created_at timestamptz not null,
    next_attempt_at timestamptz not null,
    finished_at timestamptz,
    state text not null default 'open' check (state in ('open', 'done', 'failed', 'superseded', 'fallback', 'broken')),
    outcome text not null default '',
    foreign key (test, chain_id) references codegraph_chains (test, chain_id),
    unique (test, chain_id, run_sequence),
    check ((state = 'open') = (finished_at is null)),
    check ((run_sequence is not null) = (kind in ('full', 'update')))
);
create unique index codegraph_runs_open_work on codegraph_runs (test, work_key) where state = 'open';

create table codegraph_attempts (
    run_id uuid not null references codegraph_runs (run_id),
    -- attempt_number counts the Job attempts of one run, a handful at most.
    -- squawk-ignore prefer-bigint-over-int
    attempt_number integer not null check (attempt_number > 0),
    job_name text not null unique,
    request jsonb not null,
    created_at timestamptz not null,
    job_created_at timestamptz,
    finished_at timestamptz,
    outcome text not null default '',
    result jsonb,
    primary key (run_id, attempt_number)
);
create unique index codegraph_attempts_open_run on codegraph_attempts (run_id) where finished_at is null;

create table codegraph_withdrawals (
    test boolean not null references codegraph_lists (test),
    generation uuid not null,
    chain_id uuid,
    requested_at timestamptz not null,
    finished_at timestamptz,
    primary key (test, generation),
    foreign key (test, chain_id) references codegraph_chains (test, chain_id)
);

grant select (test, revision) on codegraph_lists to dispatch_reader;
grant select (test, repository_id, repo, default_branch, enabled, authorization_only, fault) on codegraph_sources to dispatch_reader;
grant select (test, hash, release, archive_sha256, engine_json, settings, state, version, activated_at, retire_at) on codegraph_engines to dispatch_reader;
grant select (chain_id, test, repository_id, engine_hash, due_version, covered_version, last_run_sequence, last_success_at, last_error, state, next_gc_at, retired_at, gc_stopped) on codegraph_chains to dispatch_reader;
grant select (run_id, test, chain_id, work_key, run_sequence, kind, request, created_at, next_attempt_at, finished_at, state, outcome) on codegraph_runs to dispatch_reader;
grant select (run_id, attempt_number, job_name, request, created_at, job_created_at, finished_at, outcome, result) on codegraph_attempts to dispatch_reader;
grant select (test, generation, chain_id, requested_at, finished_at) on codegraph_withdrawals to dispatch_reader;
