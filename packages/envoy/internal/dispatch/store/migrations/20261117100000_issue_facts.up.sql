-- replaces: 20261117100000_issue_facts.up.sql sha256:6e2b9f2be57fbd1bdc4d91c9329939ddeda5959224e5b5dee376ccfe37867af2
-- replaces: 20261117100000_issue_facts.up.sql sha256:c30b459b22eaf487316c2d622be6b61ef0ff27e78c70873050494d59a4266fa3
-- replaces: 20261117100000_issue_facts.up.sql sha256:498fb6373c3a4aa861d6ff488e9b1366d3bfb66d955da8de87d04f68c6087aab
-- replaces: 20261117100000_issue_facts.up.sql sha256:cb41e3ff648f2e5c0f9db3dbe9f9927151ea97d92747c56c044b35f85f9837cc
-- replaces: 20261117100000_issue_facts.up.sql sha256:f503d80ce1534f0c81215b99597bc85a4cc71a552341d541b2444913cfafbf89
-- replaces: 20261117100000_issue_facts.up.sql sha256:787b7b8467fe4efb401c0a0e28e59a535d16b130184f2beeb56a5e497a424659
create table issue_facts (
    project_key text not null,
    issue_key text not null,
    opened_at timestamptz,
    closed_at timestamptz,
    hours_by_phase jsonb not null default '{}'::jsonb,
    work_hours double precision not null default 0,
    review_rounds integer not null default 0,
    root_key text not null default '',
    tree_depth integer not null default 0,
    slot_hours double precision not null default 0,
    waiting_reason text,
    work_first_at timestamptz,
    work_last_at timestamptz,
    updated_at timestamptz not null default now(),
    backlog_or_icebox_hours double precision not null default 0,
    queued_hours double precision not null default 0,
    started_at timestamptz,
    merged_at timestamptz,
    bars jsonb not null default '{}'::jsonb,
    idle_by_role jsonb not null default '{}'::jsonb,
    slot_wait_hours double precision not null default 0,
    sent_back boolean not null default false,
    implementing_after_first_review double precision not null default 0,
    testing_after_first_review double precision not null default 0,
    children integer not null default 0,
    repo text,
    as_of timestamptz,
    growth jsonb not null default '{}'::jsonb,
    written_build text not null default '',
    primary key (project_key, issue_key)
);
create index issue_facts_closed on issue_facts (project_key, closed_at desc);
create index issue_facts_root on issue_facts (project_key, root_key);
create index issue_facts_written_build on issue_facts (project_key, written_build);
create index issue_facts_merged on issue_facts (merged_at) where merged_at is not null;

create table issue_facts_cursor (
    name text primary key,
    position bigint not null default 0,
    at timestamptz,
    updated_at timestamptz not null default now()
);
