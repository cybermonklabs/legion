-- The server records every read it releases to a command worker. A worker cannot suppress a row
-- here by withholding the step that would have described the read, so a publication can be held
-- to the sources the run actually received.
create table going_run_sources (
    run_id uuid not null references going_runs (id) on delete cascade,
    tool text not null,
    arguments jsonb,
    path text not null,
    released_at timestamptz not null default statement_timestamp(),
    primary key (run_id, tool, path)
);

create index going_run_sources_run on going_run_sources (run_id, released_at);
